package server

import (
	"fmt"
	"net/http"
	"strings"
)

// cmdScript is a structured Windows .cmd batch script builder that enforces
// CRLF line endings and automatic cmd.exe metacharacter escaping (&, >, <, |)
// in titles and echo statements.
type cmdScript struct {
	b strings.Builder
}

func newCmdScript(title string, delayedExpansion bool) *cmdScript {
	s := &cmdScript{}
	s.Line("@echo off")
	if delayedExpansion {
		s.Line("setlocal EnableExtensions EnableDelayedExpansion")
	} else {
		s.Line("setlocal EnableExtensions")
	}
	s.Line("chcp 65001 >nul 2>&1")
	if strings.TrimSpace(title) != "" {
		s.Title(title)
	}
	s.Blank()
	return s
}

// escapeCmdText escapes cmd.exe command-chaining and redirection metacharacters
// (&, |, <, >) outside quotes for safe use in title and echo lines.
// Carets already escaping a metacharacter are preserved without double-escaping.
func escapeCmdText(text string) string {
	var out strings.Builder
	out.Grow(len(text) + 8)
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if ch == '^' && i+1 < len(text) {
			next := text[i+1]
			if next == '&' || next == '|' || next == '<' || next == '>' || next == '^' {
				out.WriteByte(ch)
				out.WriteByte(next)
				i++
				continue
			}
		}
		switch ch {
		case '&', '|', '<', '>':
			out.WriteByte('^')
			out.WriteByte(ch)
		default:
			out.WriteByte(ch)
		}
	}
	return out.String()
}

// escapeCmdParenBlock escapes a line echoed inside a parenthesized redirection block:
// > "%PS1%" ( echo ... )
func escapeCmdParenBlock(line string) string {
	return strings.NewReplacer(
		"^", "^^",
		"&", "^&",
		"|", "^|",
		"<", "^<",
		">", "^>",
		")", "^)",
		"%", "%%",
	).Replace(line)
}

func (s *cmdScript) Title(text string) {
	s.Line("title " + escapeCmdText(text))
}

func (s *cmdScript) Blank() {
	s.b.WriteString("\r\n")
}

func (s *cmdScript) Line(raw string) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	for _, part := range strings.Split(raw, "\n") {
		s.b.WriteString(part)
		s.b.WriteString("\r\n")
	}
}

func (s *cmdScript) Linef(format string, args ...any) {
	s.Line(fmt.Sprintf(format, args...))
}

func (s *cmdScript) Echo(text string) {
	s.EchoIndent("", text)
}

func (s *cmdScript) EchoIndent(indent, text string) {
	if text == "" {
		s.Line(indent + "echo.")
		return
	}
	s.Line(indent + "echo " + escapeCmdText(text))
}

func (s *cmdScript) RequireAdmin(errMsg string) {
	if strings.TrimSpace(errMsg) == "" {
		errMsg = `[LOI] Vui long nhap chuot phai vao file .cmd nay va chon "Run as administrator".`
	}
	s.Line("net session >nul 2>&1")
	s.Line("if not %errorlevel%==0 (")
	s.EchoIndent("    ", errMsg)
	s.Line("    pause")
	s.Line("    exit /b 1")
	s.Line(")")
	s.Blank()
}

func (s *cmdScript) PowerShell(command string, suppressOutput bool) {
	line := `powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "` + command + `"`
	if suppressOutput {
		line += " >nul 2>&1"
	}
	s.Line(line)
}

func (s *cmdScript) WritePSFile(envVar string, psLines []string) {
	s.Linef(`> "%%%s%%" (`, envVar)
	for _, ln := range psLines {
		if ln == "" {
			s.Line("    echo.")
			continue
		}
		s.Line("    echo " + escapeCmdParenBlock(ln))
	}
	s.Line(")")
}

func (s *cmdScript) String() string {
	return s.b.String()
}

func serveCmdScript(w http.ResponseWriter, filename, script string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(script))
}
