package mcast

import (
	"io"
	"sync"
)

// pipeRing is a bounded circular buffer connecting ReceiveToWriter to a streaming
// io.ReadCloser consumer so slow downstream reads (e.g. zstd/partclone) do not stall
// PacketAck on every 175 KiB block.
type pipeRing struct {
	mu      sync.Mutex
	notEmp  *sync.Cond
	notFull *sync.Cond

	buf   []byte
	rpos  int
	wpos  int
	count int

	rclosed bool
	rerr    error
	wclosed bool
	werr    error
}

func newPipeRing(capacity int) *pipeRing {
	if capacity <= 0 {
		capacity = 4 << 20
	}
	p := &pipeRing{
		buf: make([]byte, capacity),
	}
	p.notEmp = sync.NewCond(&p.mu)
	p.notFull = sync.NewCond(&p.mu)
	return p
}

func (p *pipeRing) Write(data []byte) (int, error) {
	if len(data) == 0 {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.wclosed {
			return 0, io.ErrClosedPipe
		}
		if p.rclosed {
			if p.rerr != nil {
				return 0, p.rerr
			}
			return 0, io.ErrClosedPipe
		}
		return 0, nil
	}

	written := 0
	p.mu.Lock()
	defer p.mu.Unlock()

	for written < len(data) {
		for p.count == len(p.buf) && !p.rclosed && !p.wclosed {
			p.notFull.Wait()
		}
		if p.wclosed {
			return written, io.ErrClosedPipe
		}
		if p.rclosed {
			if p.rerr != nil {
				return written, p.rerr
			}
			return written, io.ErrClosedPipe
		}

		avail := len(p.buf) - p.count
		n := len(data) - written
		if n > avail {
			n = avail
		}
		first := len(p.buf) - p.wpos
		if first > n {
			first = n
		}
		copy(p.buf[p.wpos:p.wpos+first], data[written:written+first])
		if n > first {
			copy(p.buf[0:n-first], data[written+first:written+n])
		}
		p.wpos = (p.wpos + n) % len(p.buf)
		p.count += n
		written += n
		p.notEmp.Signal()
	}
	return written, nil
}

func (p *pipeRing) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	for p.count == 0 && !p.wclosed && !p.rclosed {
		p.notEmp.Wait()
	}
	if p.count == 0 {
		if p.wclosed {
			if p.werr != nil {
				return 0, p.werr
			}
			return 0, io.EOF
		}
		if p.rclosed {
			return 0, io.ErrClosedPipe
		}
	}

	n := len(dst)
	if n > p.count {
		n = p.count
	}
	first := len(p.buf) - p.rpos
	if first > n {
		first = n
	}
	copy(dst[:first], p.buf[p.rpos:p.rpos+first])
	if n > first {
		copy(dst[first:n], p.buf[0:n-first])
	}
	p.rpos = (p.rpos + n) % len(p.buf)
	p.count -= n
	p.notFull.Signal()
	return n, nil
}

func (p *pipeRing) CloseWithError(err error) error {
	p.mu.Lock()
	if !p.wclosed {
		p.wclosed = true
		p.werr = err
		p.notEmp.Broadcast()
		p.notFull.Broadcast()
	}
	p.mu.Unlock()
	return nil
}

func (p *pipeRing) Close() error {
	p.mu.Lock()
	if !p.rclosed {
		p.rclosed = true
		p.rerr = io.ErrClosedPipe
		p.notEmp.Broadcast()
		p.notFull.Broadcast()
	}
	p.mu.Unlock()
	return nil
}
