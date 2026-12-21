package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
)

// WinAgentDiscoveryOptions configures the UDP broadcast responder for Windows Lab Agents.
type WinAgentDiscoveryOptions struct {
	Port            int
	GetServerIP     func() string
	HTTPPort        int
	Version         string
	GetClusterToken func() string
	Logf            func(format string, args ...any)
}

// WinAgentDiscoveryServer listens on UDP (default :18088) and replies to authenticated
// LANDEPLOY-DISCOVER-v1 broadcasts so Windows agents automatically find the server even when its IP changes.
type WinAgentDiscoveryServer struct {
	opts    WinAgentDiscoveryOptions
	mu      sync.Mutex
	conn    net.PacketConn
	running bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// NewWinAgentDiscoveryServer constructs a UDP discovery responder.
func NewWinAgentDiscoveryServer(opts WinAgentDiscoveryOptions) *WinAgentDiscoveryServer {
	if opts.Port <= 0 {
		opts.Port = contract.WinAgentDiscoveryPort
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	return &WinAgentDiscoveryServer{opts: opts}
}

// Start binds the UDP listener and starts responding to valid discovery probes.
func (s *WinAgentDiscoveryServer) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil
	}
	var lc net.ListenConfig
	conn, err := lc.ListenPacket(ctx, "udp4", fmt.Sprintf(":%d", s.opts.Port))
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.conn = conn
	s.cancel = cancel
	s.done = make(chan struct{})
	s.running = true

	go s.serveLoop(runCtx, conn, s.done)
	return nil
}

// Addr returns the bound local UDP address (useful when Port is 0 in tests).
func (s *WinAgentDiscoveryServer) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil {
		return nil
	}
	return s.conn.LocalAddr()
}

// IsRunning reports whether the UDP discovery responder is actively listening.
func (s *WinAgentDiscoveryServer) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// Stop closes the UDP socket and waits for the listener loop to exit cleanly.
func (s *WinAgentDiscoveryServer) Stop() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	cancel := s.cancel
	conn := s.conn
	done := s.done
	s.running = false
	s.conn = nil
	s.cancel = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

func (s *WinAgentDiscoveryServer) serveLoop(ctx context.Context, conn net.PacketConn, done chan struct{}) {
	defer close(done)
	buf := make([]byte, 2048)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, remoteAddr, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return
		}
		var req contract.WinAgentDiscoveryRequest
		if err := json.Unmarshal(buf[:n], &req); err != nil {
			continue
		}
		if req.Magic != contract.WinAgentDiscoveryMagic {
			continue
		}
		token := ""
		if s.opts.GetClusterToken != nil {
			token = strings.TrimSpace(s.opts.GetClusterToken())
		}
		expectedHash := contract.HashAgentToken(token)
		if expectedHash == "" || !strings.EqualFold(strings.TrimSpace(req.TokenHash), expectedHash) {
			continue
		}

		ip := ""
		if s.opts.GetServerIP != nil {
			ip = strings.TrimSpace(s.opts.GetServerIP())
		}
		if ip == "" {
			continue
		}
		resp := contract.WinAgentDiscoveryResponse{
			Magic:     contract.WinAgentDiscoveryMagic,
			ServerURL: fmt.Sprintf("http://%s:%d", ip, s.opts.HTTPPort),
			ServerIP:  ip,
			HTTPPort:  s.opts.HTTPPort,
			Version:   s.opts.Version,
		}
		payload, err := json.Marshal(resp)
		if err != nil {
			continue
		}
		_, _ = conn.WriteTo(payload, remoteAddr)
	}
}
