package iscsi

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxRecvDataSegment = 65536
	connIdleTimeout           = 120 * time.Second
)

// Target describes a single read-only ISO image exposed as an iSCSI target (LUN 0).
type Target struct {
	IQN  string
	Name string
	Path string
	Size int64
}

// TargetResolver maps iSCSI TargetNames (IQNs) to local WinPE ISO files.
type TargetResolver interface {
	ListTargets() []Target
	ResolveTarget(iqn string) (Target, bool)
}

// Server is a lightweight, stdlib-only read-only iSCSI target server (RFC 3720)
// designed to expose WinPE ISOs as virtual CD/DVD-ROM drives for iPXE sanhook
// and Windows MSiSCSI (iBFT).
type Server struct {
	addr     string
	resolver TargetResolver

	mu     sync.Mutex
	ln     net.Listener
	closed bool
	conns  map[net.Conn]struct{}
	wg     sync.WaitGroup
}

// NewServer constructs a read-only iSCSI target server bound to addr (e.g. ":3260").
func NewServer(addr string, resolver TargetResolver) *Server {
	return &Server{
		addr:     addr,
		resolver: resolver,
		conns:    make(map[net.Conn]struct{}),
	}
}

// ListenAndStart binds the TCP listener and begins accepting initiator sessions in the background.
// Returns the bound TCP port so callers (and tests binding ":0") can construct sanhook URIs.
func (s *Server) ListenAndStart(ctx context.Context) (int, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.addr)
	if err != nil {
		return 0, err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = ln.Close()
		return 0, errors.New("iscsi: server already closed")
	}
	s.ln = ln
	s.mu.Unlock()

	port := 0
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		port = tcpAddr.Port
	}

	s.wg.Add(1)
	go s.acceptLoop(ln)
	return port, nil
}

// Close stops accepting new connections and terminates active sessions cleanly.
func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	ln := s.ln
	s.ln = nil
	active := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		active = append(active, c)
	}
	s.mu.Unlock()

	var firstErr error
	if ln != nil {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			firstErr = err
		}
	}
	for _, c := range active {
		_ = c.Close()
	}
	s.wg.Wait()
	return firstErr
}

func (s *Server) acceptLoop(ln net.Listener) {
	defer s.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return
			}
			continue
		}
		if tcpConn, ok := conn.(*net.TCPConn); ok {
			_ = tcpConn.SetNoDelay(true)
			_ = tcpConn.SetKeepAlive(true)
			_ = tcpConn.SetKeepAlivePeriod(30 * time.Second)
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns[conn] = struct{}{}
		s.mu.Unlock()

		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				_ = c.Close()
			}()
			s.serveConn(c)
		}(conn)
	}
}

type sessionState struct {
	conn              net.Conn
	resolver          TargetResolver
	loggedIn          bool
	discovery         bool
	target            Target
	file              *os.File
	lun               *cdromLUN
	statSN            uint32
	expCmdSN          uint32
	tsih              uint16
	maxRecvDataSegLen int
	readBuf           []byte
	reqBuf            []byte
}

func (s *Server) serveConn(conn net.Conn) {
	sess := &sessionState{
		conn:              conn,
		resolver:          s.resolver,
		maxRecvDataSegLen: defaultMaxRecvDataSegment,
	}
	defer func() {
		if sess.file != nil {
			_ = sess.file.Close()
		}
	}()

	var req pdu
	for {
		_ = conn.SetDeadline(time.Now().Add(connIdleTimeout))
		err := readPDUInto(conn, &req, &sess.reqBuf)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				var netErr net.Error
				if !errors.As(err, &netErr) || !netErr.Timeout() {
					log.Printf("[iSCSI] Ngắt kết nối từ %s: %v", conn.RemoteAddr(), err)
				}
			}
			return
		}

		if err := sess.handlePDU(&req); err != nil {
			if errors.Is(err, errSessionLogout) {
				return
			}
			log.Printf("[iSCSI] Lỗi xử lý PDU opcode=0x%02x từ %s: %v", req.opcode(), conn.RemoteAddr(), err)
			return
		}
	}
}

var errSessionLogout = errors.New("iscsi: session logout")

func (st *sessionState) advanceCmdSN(req *pdu) {
	if !req.immediate() {
		cmdSN := req.cmdSN()
		if cmdSN >= st.expCmdSN || st.expCmdSN == 0 {
			st.expCmdSN = cmdSN + 1
		}
	}
}

func (st *sessionState) nextStatSN() uint32 {
	sn := st.statSN
	st.statSN++
	return sn
}

func (st *sessionState) handlePDU(req *pdu) error {
	switch req.opcode() {
	case opLoginReq:
		return st.handleLogin(req)
	case opTextReq:
		return st.handleText(req)
	case opNopOut:
		return st.handleNopOut(req)
	case opTaskMgmtReq:
		return st.handleTaskMgmt(req)
	case opSCSICmd:
		return st.handleSCSICmd(req)
	case opLogoutReq:
		return st.handleLogout(req)
	default:
		return errUnsupportedOpcode
	}
}

func (st *sessionState) handleLogin(req *pdu) error {
	params := parseTextParams(req.data)
	st.expCmdSN = req.cmdSN()

	if v, ok := params["MaxRecvDataSegmentLength"]; ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 8192 {
			if n > maxDataSegLength {
				n = maxDataSegLength
			}
			st.maxRecvDataSegLen = n
		}
	}

	if strings.EqualFold(params["SessionType"], "Discovery") {
		st.discovery = true
	}

	var respBHS [bhsSize]byte
	respBHS[0] = opLoginResp
	// Copy ISID (bytes 8..13) from Login Request
	copy(respBHS[8:14], req.bhs[8:14])
	binary.BigEndian.PutUint32(respBHS[16:20], req.itt())
	binary.BigEndian.PutUint32(respBHS[24:28], st.nextStatSN())
	binary.BigEndian.PutUint32(respBHS[28:32], st.expCmdSN)
	binary.BigEndian.PutUint32(respBHS[32:36], st.expCmdSN+64)

	csg := (req.bhs[1] >> 2) & 0x03
	nsg := req.bhs[1] & 0x03
	transit := req.bhs[1]&0x80 != 0

	if !st.discovery {
		if targetName := strings.TrimSpace(params["TargetName"]); targetName != "" && st.lun == nil {
			if st.resolver == nil {
				return st.writeLoginError(&respBHS, 0x02, 0x03)
			}
			tgt, ok := st.resolver.ResolveTarget(targetName)
			if !ok {
				return st.writeLoginError(&respBHS, 0x02, 0x03) // Target not found
			}
			f, err := os.Open(tgt.Path)
			if err != nil {
				return st.writeLoginError(&respBHS, 0x03, 0x01) // Service unavailable
			}
			info, err := f.Stat()
			if err != nil || info.IsDir() {
				_ = f.Close()
				return st.writeLoginError(&respBHS, 0x03, 0x01)
			}
			tgt.Size = info.Size()
			st.target = tgt
			st.file = f
			st.lun = newCDROMLUN(f, tgt.Size, tgt.IQN)
		}
	}

	var respPairs [][2]string
	if csg == 0 {
		respPairs = append(respPairs, [2]string{"AuthMethod", "None"})
	}
	if csg == 1 || (transit && nsg == 3) {
		respPairs = append(respPairs,
			[2]string{"TargetPortalGroupTag", "1"},
			[2]string{"HeaderDigest", "None"},
			[2]string{"DataDigest", "None"},
			[2]string{"InitialR2T", "Yes"},
			[2]string{"ImmediateData", "No"},
			[2]string{"MaxRecvDataSegmentLength", strconv.Itoa(maxDataSegLength)},
			[2]string{"FirstBurstLength", "65536"},
			[2]string{"MaxBurstLength", strconv.Itoa(maxDataSegLength)},
			[2]string{"DefaultTime2Wait", "0"},
			[2]string{"DefaultTime2Retain", "0"},
			[2]string{"MaxOutstandingR2T", "1"},
			[2]string{"DataPDUInOrder", "Yes"},
			[2]string{"DataSequenceInOrder", "Yes"},
			[2]string{"ErrorRecoveryLevel", "0"},
			[2]string{"MaxConnections", "1"},
		)
	}

	respFlags := (csg << 2)
	if transit {
		respFlags |= 0x80 | nsg
		if nsg == 3 {
			st.loggedIn = true
			st.tsih = 1
			binary.BigEndian.PutUint16(respBHS[14:16], st.tsih)
		}
	}
	respBHS[1] = respFlags
	// StatusClass=0x00, StatusDetail=0x00 (Success) at bytes 36..37
	return writePDU(st.conn, &respBHS, encodeTextParams(respPairs))
}

func (st *sessionState) writeLoginError(respBHS *[bhsSize]byte, statusClass, statusDetail byte) error {
	respBHS[36] = statusClass
	respBHS[37] = statusDetail
	_ = writePDU(st.conn, respBHS, nil)
	return fmt.Errorf("iscsi: login rejected class=0x%02x detail=0x%02x", statusClass, statusDetail)
}

func (st *sessionState) handleText(req *pdu) error {
	st.advanceCmdSN(req)
	params := parseTextParams(req.data)

	var respPairs [][2]string
	if _, ok := params["SendTargets"]; ok && st.resolver != nil {
		portalAddr := st.localPortalAddress()
		for _, tgt := range st.resolver.ListTargets() {
			respPairs = append(respPairs, [2]string{"TargetName", tgt.IQN})
			if portalAddr != "" {
				respPairs = append(respPairs, [2]string{"TargetAddress", portalAddr + ",1"})
			}
		}
	}

	var respBHS [bhsSize]byte
	respBHS[0] = opTextResp
	respBHS[1] = flagFinal
	copy(respBHS[8:16], req.bhs[8:16])
	binary.BigEndian.PutUint32(respBHS[16:20], req.itt())
	binary.BigEndian.PutUint32(respBHS[20:24], 0xFFFFFFFF) // Target Transfer Tag
	binary.BigEndian.PutUint32(respBHS[24:28], st.nextStatSN())
	binary.BigEndian.PutUint32(respBHS[28:32], st.expCmdSN)
	binary.BigEndian.PutUint32(respBHS[32:36], st.expCmdSN+64)
	return writePDU(st.conn, &respBHS, encodeTextParams(respPairs))
}

func (st *sessionState) localPortalAddress() string {
	tcpAddr, ok := st.conn.LocalAddr().(*net.TCPAddr)
	if !ok || tcpAddr.IP == nil {
		return ""
	}
	return net.JoinHostPort(tcpAddr.IP.String(), strconv.Itoa(tcpAddr.Port))
}

func (st *sessionState) handleNopOut(req *pdu) error {
	st.advanceCmdSN(req)
	// Per RFC 3720 Section 10.18, if ITT == 0xFFFFFFFF the NOP-Out is a response to a target ping; no reply.
	if req.itt() == 0xFFFFFFFF {
		return nil
	}
	var respBHS [bhsSize]byte
	respBHS[0] = opNopIn
	respBHS[1] = flagFinal
	copy(respBHS[8:16], req.bhs[8:16])
	binary.BigEndian.PutUint32(respBHS[16:20], req.itt())
	binary.BigEndian.PutUint32(respBHS[20:24], 0xFFFFFFFF)
	binary.BigEndian.PutUint32(respBHS[24:28], st.statSN) // NOP-In does not advance StatSN
	binary.BigEndian.PutUint32(respBHS[28:32], st.expCmdSN)
	binary.BigEndian.PutUint32(respBHS[32:36], st.expCmdSN+64)
	return writePDU(st.conn, &respBHS, req.data)
}

func (st *sessionState) handleTaskMgmt(req *pdu) error {
	st.advanceCmdSN(req)
	var respBHS [bhsSize]byte
	respBHS[0] = opTaskMgmtResp
	respBHS[1] = flagFinal
	respBHS[2] = 0x00 // Function complete
	binary.BigEndian.PutUint32(respBHS[16:20], req.itt())
	binary.BigEndian.PutUint32(respBHS[24:28], st.nextStatSN())
	binary.BigEndian.PutUint32(respBHS[28:32], st.expCmdSN)
	binary.BigEndian.PutUint32(respBHS[32:36], st.expCmdSN+64)
	return writePDU(st.conn, &respBHS, nil)
}

func (st *sessionState) handleLogout(req *pdu) error {
	st.advanceCmdSN(req)
	var respBHS [bhsSize]byte
	respBHS[0] = opLogoutResp
	respBHS[1] = flagFinal
	respBHS[2] = 0x00 // Closed successfully
	binary.BigEndian.PutUint32(respBHS[16:20], req.itt())
	binary.BigEndian.PutUint32(respBHS[24:28], st.nextStatSN())
	binary.BigEndian.PutUint32(respBHS[28:32], st.expCmdSN)
	binary.BigEndian.PutUint32(respBHS[32:36], st.expCmdSN+64)
	_ = writePDU(st.conn, &respBHS, nil)
	if tc, ok := st.conn.(*net.TCPConn); ok {
		// Half-close write side before Close() so Windows Winsock delivers the final
		// Logout Response bytes cleanly instead of resetting the peer with WSAECONNRESET.
		_ = tc.CloseWrite()
	}
	return errSessionLogout
}

func (st *sessionState) handleSCSICmd(req *pdu) error {
	st.advanceCmdSN(req)

	expectedLen := binary.BigEndian.Uint32(req.bhs[20:24])
	cdb := req.bhs[32:48]

	var res scsiResult
	if st.lun == nil {
		res = checkCondition(senseIllegalRequest, ascInvalidCommandOpcode)
	} else {
		res = st.lun.execute(cdb, expectedLen, &st.readBuf)
	}

	// If good status with data payload, stream SCSI Data-In PDUs and carry Status on the final chunk.
	if res.status == scsiStatusGood && len(res.data) > 0 {
		chunkMax := st.maxRecvDataSegLen
		if chunkMax <= 0 {
			chunkMax = defaultMaxRecvDataSegment
		}
		var dataSN uint32
		total := len(res.data)
		for off := 0; off < total; off += chunkMax {
			end := off + chunkMax
			if end > total {
				end = total
			}
			isLast := end == total

			var bhs [bhsSize]byte
			bhs[0] = opDataIn
			if isLast {
				// F=1 (Final) | S=1 (Status present)
				bhs[1] = flagFinal | 0x01
				if expectedLen > uint32(total) {
					bhs[1] |= 0x02 // U=1 (Residual underflow)
					binary.BigEndian.PutUint32(bhs[44:48], expectedLen-uint32(total))
				}
				bhs[3] = scsiStatusGood
				binary.BigEndian.PutUint32(bhs[24:28], st.nextStatSN())
			}
			binary.BigEndian.PutUint32(bhs[16:20], req.itt())
			binary.BigEndian.PutUint32(bhs[20:24], 0xFFFFFFFF)
			binary.BigEndian.PutUint32(bhs[28:32], st.expCmdSN)
			binary.BigEndian.PutUint32(bhs[32:36], st.expCmdSN+64)
			binary.BigEndian.PutUint32(bhs[36:40], dataSN)
			binary.BigEndian.PutUint32(bhs[40:44], uint32(off))
			dataSN++

			if err := writePDU(st.conn, &bhs, res.data[off:end]); err != nil {
				return err
			}
		}
		return nil
	}

	// Zero-data Good status or Check Condition with Sense data -> SCSI Response PDU.
	var respBHS [bhsSize]byte
	respBHS[0] = opSCSIResp
	respBHS[1] = flagFinal
	if res.status == scsiStatusGood && expectedLen > 0 {
		respBHS[1] |= 0x02 // Residual underflow
		binary.BigEndian.PutUint32(respBHS[44:48], expectedLen)
	}
	respBHS[2] = 0x00 // Command completed at target
	respBHS[3] = res.status
	binary.BigEndian.PutUint32(respBHS[16:20], req.itt())
	binary.BigEndian.PutUint32(respBHS[24:28], st.nextStatSN())
	binary.BigEndian.PutUint32(respBHS[28:32], st.expCmdSN)
	binary.BigEndian.PutUint32(respBHS[32:36], st.expCmdSN+64)

	var senseBuf [2 + 18]byte
	var sensePayload []byte
	if len(res.sense) > 0 {
		if 2+len(res.sense) <= len(senseBuf) {
			sensePayload = senseBuf[:2+len(res.sense)]
		} else {
			sensePayload = make([]byte, 2+len(res.sense))
		}
		binary.BigEndian.PutUint16(sensePayload[0:2], uint16(len(res.sense)))
		copy(sensePayload[2:], res.sense)
	}
	return writePDU(st.conn, &respBHS, sensePayload)
}
