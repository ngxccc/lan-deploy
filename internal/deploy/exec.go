package deploy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
)

const (
	maxCommandPipelineDepth = 8
	maxUpstreamStderrBytes  = 16 * 1024
	maxStreamLineBytes      = 256 * 1024
)

// CommandRunner executes structured shell-free CommandSpec invocations and pipelines.
type CommandRunner interface {
	Run(ctx context.Context, spec CommandSpec) ([]byte, error)
	RunStream(ctx context.Context, spec CommandSpec, onLine func(string)) error
}

// OSCommandRunner is the default CommandRunner backed by RunCommand and RunCommandStream.
type OSCommandRunner struct{}

func (OSCommandRunner) Run(ctx context.Context, spec CommandSpec) ([]byte, error) {
	return RunCommand(ctx, spec)
}

func (OSCommandRunner) RunStream(ctx context.Context, spec CommandSpec, onLine func(string)) error {
	return RunCommandStream(ctx, spec, onLine)
}

func commandRunnerOrDefault(r CommandRunner) CommandRunner {
	if r != nil {
		return r
	}
	return OSCommandRunner{}
}

// CommandSpec describes a structured process invocation or os/exec pipeline without invoking a shell.
type CommandSpec struct {
	Name         string
	Args         []string
	Stdin        string
	StdinReader  io.Reader
	StdoutWriter io.Writer
	PipeFrom     *CommandSpec
}

// Validate checks that every stage in the pipeline is well-formed and acyclic.
func (c CommandSpec) Validate() error {
	_, err := c.flattenStages()
	return err
}

// String renders a human-readable representation of the command or pipeline for logs.
func (c CommandSpec) String() string {
	stages, err := c.flattenStages()
	if err != nil {
		return strings.TrimSpace(c.Name + " " + strings.Join(c.Args, " "))
	}
	parts := make([]string, 0, len(stages))
	for _, st := range stages {
		if len(st.Args) == 0 {
			parts = append(parts, st.Name)
		} else {
			parts = append(parts, st.Name+" "+strings.Join(st.Args, " "))
		}
	}
	return strings.Join(parts, " | ")
}

func (c CommandSpec) flattenStages() ([]*CommandSpec, error) {
	var rev []*CommandSpec
	seen := make(map[*CommandSpec]bool)

	cur := &c
	for depth := 0; cur != nil; depth++ {
		if depth >= maxCommandPipelineDepth {
			return nil, fmt.Errorf("command pipeline exceeds maximum depth %d", maxCommandPipelineDepth)
		}
		if seen[cur] {
			return nil, errors.New("command pipeline contains a cycle")
		}
		seen[cur] = true

		if strings.TrimSpace(cur.Name) == "" {
			return nil, errors.New("command name is required")
		}
		if cur.Stdin != "" && cur.PipeFrom != nil {
			return nil, fmt.Errorf("command %q cannot set both Stdin and PipeFrom", cur.Name)
		}
		if cur.StdinReader != nil && (cur.Stdin != "" || cur.PipeFrom != nil) {
			return nil, fmt.Errorf("command %q cannot combine StdinReader with Stdin or PipeFrom", cur.Name)
		}
		if depth > 0 && cur.StdoutWriter != nil {
			return nil, fmt.Errorf("command %q cannot set StdoutWriter on an upstream pipeline stage", cur.Name)
		}
		rev = append(rev, cur)
		cur = cur.PipeFrom
	}

	stages := make([]*CommandSpec, len(rev))
	for i := range rev {
		stages[i] = rev[len(rev)-1-i]
	}
	return stages, nil
}

type limitedBuffer struct {
	limit int
	buf   bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() < b.limit {
		rem := b.limit - b.buf.Len()
		if len(p) <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}

const maxRunCommandOutputBytes = 8 << 20 // 8 MiB cap for buffered RunCommand output

func (b *limitedBuffer) String() string {
	return strings.TrimSpace(b.buf.String())
}

func (b *limitedBuffer) Bytes() []byte {
	return b.buf.Bytes()
}

// RunCommand executes spec (including any PipeFrom pipeline) and returns the final stage's combined output
// capped at 8 MiB. Fails if any stage in the pipeline exits non-zero.
func RunCommand(ctx context.Context, spec CommandSpec) ([]byte, error) {
	stages, err := spec.flattenStages()
	if err != nil {
		return nil, err
	}

	finalOut := &limitedBuffer{limit: maxRunCommandOutputBytes}
	var outMu sync.Mutex
	err = runPipeline(ctx, stages, nil, func(finalCmd *exec.Cmd) (func(), error) {
		if spec.StdoutWriter != nil {
			finalCmd.Stdout = spec.StdoutWriter
			finalCmd.Stderr = &lockedWriter{mu: &outMu, w: finalOut}
		} else {
			finalCmd.Stdout = &lockedWriter{mu: &outMu, w: finalOut}
			finalCmd.Stderr = &lockedWriter{mu: &outMu, w: finalOut}
		}
		return func() {}, nil
	})
	if err != nil {
		outStr := finalOut.String()
		if outStr != "" {
			return finalOut.Bytes(), fmt.Errorf("command %q failed: %w (output: %s)", spec.String(), err, outStr)
		}
		return finalOut.Bytes(), fmt.Errorf("command %q failed: %w", spec.String(), err)
	}
	return finalOut.Bytes(), nil
}

// RunCommandStream executes spec, streaming final-stage stdout/stderr and upstream-stage
// stderr lines (split on '\n' or '\r') to onLine and checking that every upstream stage exits 0.
// When spec.StdoutWriter is set, final-stage stdout is routed directly to StdoutWriter without
// line splitting while stderr is still streamed to onLine.
func RunCommandStream(ctx context.Context, spec CommandSpec, onLine func(string)) error {
	stages, err := spec.flattenStages()
	if err != nil {
		return err
	}

	var lineMu sync.Mutex
	emitLine := func(raw string) {
		if onLine == nil {
			return
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			return
		}
		lineMu.Lock()
		onLine(line)
		lineMu.Unlock()
	}

	var upstreamEmit func(string)
	if onLine != nil {
		upstreamEmit = emitLine
	}

	return runPipeline(ctx, stages, upstreamEmit, func(finalCmd *exec.Cmd) (func(), error) {
		if spec.StdoutWriter != nil {
			finalCmd.Stdout = spec.StdoutWriter
			stderrPipe, err := finalCmd.StderrPipe()
			if err != nil {
				return nil, err
			}
			var wg sync.WaitGroup
			wg.Add(1)
			scanStderr := func(r io.Reader) {
				defer wg.Done()
				scanner := bufio.NewScanner(r)
				scanner.Buffer(make([]byte, 4096), maxStreamLineBytes)
				scanner.Split(scanLinesOrCR)
				for scanner.Scan() {
					emitLine(scanner.Text())
				}
				_, _ = io.Copy(io.Discard, r)
			}
			return func() {
				go scanStderr(stderrPipe)
				wg.Wait()
			}, nil
		}

		stdoutPipe, err := finalCmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		stderrPipe, err := finalCmd.StderrPipe()
		if err != nil {
			return nil, err
		}

		var wg sync.WaitGroup
		wg.Add(2)
		scanStream := func(r io.Reader) {
			defer wg.Done()
			scanner := bufio.NewScanner(r)
			scanner.Buffer(make([]byte, 4096), maxStreamLineBytes)
			scanner.Split(scanLinesOrCR)
			for scanner.Scan() {
				emitLine(scanner.Text())
			}
			// Always drain remaining bytes so a child writing an oversized line never deadlocks on a full pipe.
			_, _ = io.Copy(io.Discard, r)
		}
		return func() {
			go scanStream(stdoutPipe)
			go scanStream(stderrPipe)
			wg.Wait()
		}, nil
	})
}

type lineStreamWriter struct {
	buf     *limitedBuffer
	pending bytes.Buffer
	onLine  func(string)
}

func (w *lineStreamWriter) Write(p []byte) (int, error) {
	_, _ = w.buf.Write(p)
	if w.onLine == nil {
		return len(p), nil
	}
	for _, b := range p {
		if b == '\n' || b == '\r' {
			if w.pending.Len() > 0 {
				w.onLine(w.pending.String())
				w.pending.Reset()
			}
			continue
		}
		if w.pending.Len() < maxStreamLineBytes {
			w.pending.WriteByte(b)
		}
	}
	return len(p), nil
}

func (w *lineStreamWriter) Flush() {
	if w.onLine != nil && w.pending.Len() > 0 {
		w.onLine(w.pending.String())
		w.pending.Reset()
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (lw *lockedWriter) Write(p []byte) (int, error) {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return lw.w.Write(p)
}

func runPipeline(
	ctx context.Context,
	stages []*CommandSpec,
	onUpstreamStderrLine func(string),
	attachFinal func(finalCmd *exec.Cmd) (waitIO func(), err error),
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	pipeCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	n := len(stages)
	cmds := make([]*exec.Cmd, n)
	stderrBufs := make([]*limitedBuffer, n)
	var streamWriters []*lineStreamWriter
	var openFDs []*os.File
	closeAllFDs := func() {
		for _, f := range openFDs {
			_ = f.Close()
		}
		openFDs = nil
	}

	for i, st := range stages {
		cmd := exec.CommandContext(pipeCtx, st.Name, st.Args...)
		if st.StdinReader != nil {
			cmd.Stdin = st.StdinReader
		} else if st.Stdin != "" {
			cmd.Stdin = strings.NewReader(st.Stdin)
		}
		if i < n-1 {
			buf := &limitedBuffer{limit: maxUpstreamStderrBytes}
			if onUpstreamStderrLine != nil {
				sw := &lineStreamWriter{buf: buf, onLine: onUpstreamStderrLine}
				cmd.Stderr = sw
				streamWriters = append(streamWriters, sw)
			} else {
				cmd.Stderr = buf
			}
			stderrBufs[i] = buf
		}
		cmds[i] = cmd
	}

	for i := 0; i < n-1; i++ {
		pr, pw, err := os.Pipe()
		if err != nil {
			closeAllFDs()
			return fmt.Errorf("create pipeline pipe: %w", err)
		}
		cmds[i].Stdout = pw
		cmds[i+1].Stdin = pr
		openFDs = append(openFDs, pr, pw)
	}

	abortStarted := func(started int) {
		cancel()
		closeAllFDs()
		for j := 0; j < started; j++ {
			if cmds[j].Process != nil {
				_ = cmds[j].Process.Kill()
			}
			_ = cmds[j].Wait()
		}
	}

	var waitIO func()
	for i, cmd := range cmds {
		// Attach final-stage pipes only after all upstream stages start so upstream failures never leak FDs.
		if i == n-1 {
			var err error
			waitIO, err = attachFinal(cmd)
			if err != nil {
				abortStarted(i)
				return err
			}
		}
		if err := cmd.Start(); err != nil {
			abortStarted(i)
			return fmt.Errorf("start stage %d (%s): %w", i+1, stages[i].Name, err)
		}
	}

	// Close parent pipe ends immediately after starting so EOF and SIGPIPE propagate cleanly.
	closeAllFDs()

	// Drain final-stage pipes before Wait() as required by os/exec.
	waitIO()

	// Wait final stage first; if it fails early, cancel upstream stages so they do not block.
	waitErrs := make([]error, n)
	waitErrs[n-1] = cmds[n-1].Wait()
	if waitErrs[n-1] != nil {
		cancel()
	}
	for i := n - 2; i >= 0; i-- {
		waitErrs[i] = cmds[i].Wait()
	}
	for _, sw := range streamWriters {
		sw.Flush()
	}

	var primaryErr error
	var primaryIdx int
	var extraMsgs []string
	for i, wErr := range waitErrs {
		if wErr == nil {
			continue
		}
		stderrSuffix := ""
		if stderrBufs[i] != nil {
			if s := stderrBufs[i].String(); s != "" {
				stderrSuffix = fmt.Sprintf(" [stderr: %s]", s)
			}
		}
		if primaryErr == nil {
			primaryErr = wErr
			primaryIdx = i
			if stderrSuffix != "" {
				extraMsgs = append(extraMsgs, strings.TrimSpace(stderrSuffix))
			}
		} else {
			extraMsgs = append(extraMsgs, fmt.Sprintf("stage %d (%s): %v%s", i+1, stages[i].Name, wErr, stderrSuffix))
		}
	}
	if primaryErr != nil {
		if len(extraMsgs) > 0 {
			return fmt.Errorf("stage %d (%s): %w (%s)", primaryIdx+1, stages[primaryIdx].Name, primaryErr, strings.Join(extraMsgs, "; "))
		}
		return fmt.Errorf("stage %d (%s): %w", primaryIdx+1, stages[primaryIdx].Name, primaryErr)
	}
	return nil
}

// scanLinesOrCR splits streams on either '\n' or '\r' so terminal progress bars are parsed live.
func scanLinesOrCR(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}
