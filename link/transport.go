package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"slices"
	"strconv"
	"time"
)

var errPin = errors.New("identity mismatch")
var errConfirm = errors.New("confirmation cancelled")
var errPersist = errors.New("cannot save pairing")

func fingerprint(der []byte) string {
	hash := sha256.Sum256(der)
	return hex.EncodeToString(hash[:])
}

// Either peer can turn off file transfer without disabling text or images.
// Legacy peers negotiate their original protocol and never receive file frames.
const (
	protoFiles   = "sniplink/2"
	protoNoFiles = "sniplink/2-text-image"
	protoLegacy  = "sniplink/1"
)

func tlsConfig(p pairing) (*tls.Config, error) {
	key := ed25519.NewKeyFromSeed(p.Seed)
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().AddDate(10, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		return nil, err
	}
	protocols := []string{protoFiles, protoNoFiles, protoLegacy}
	if p.NoFiles {
		protocols = protocols[1:]
	}
	cfg := &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS13, SessionTicketsDisabled: true,
		NextProtos: protocols,
		// Peers have no DNS names or shared CA. TLS proves possession, then
		// a one-time pairing code authenticates the first session. Subsequent
		// sessions must match the approved peer's SPKI on BOTH ends.
		InsecureSkipVerify: p.Role == "join",
		VerifyConnection: func(cs tls.ConnectionState) error {
			if !slices.Contains(protocols, cs.NegotiatedProtocol) || len(cs.PeerCertificates) != 1 {
				return errPin
			}
			peer := cs.PeerCertificates[0]
			if _, ok := peer.PublicKey.(ed25519.PublicKey); !ok {
				return errPin
			}
			pin := fingerprint(peer.RawSubjectPublicKeyInfo)
			if p.Pin != "" && p.Pin != pin {
				return errPin
			}
			return nil
		},
	}
	if p.Role == "host" {
		cfg.ClientAuth = tls.RequireAnyClientCert
	}
	return cfg, nil
}

var errAttempts = errors.New("incorrect pairing code")

const bindMessage = "无法监听 TCP 47321，请检查端口是否被占用。"
const pairingTimeout = 90 * time.Second

// An eight-digit, single-session secret is displayed ONLY by the accepting
// computer. Bind its two directional proofs to this exact TLS session. No
// pairing code travels over the LAN. Neither proof is reusable after a retry.
func pairProof(code string, binding []byte) ([]byte, error) {
	return pbkdf2.Key(sha256.New, code, binding, 600000, 32)
}
func readProof(conn net.Conn) <-chan []byte {
	out := make(chan []byte, 1)
	go func() {
		b := make([]byte, 16)
		if _, err := io.ReadFull(conn, b); err != nil {
			b = nil
		}
		out <- b
	}()
	return out
}
func (c *controller) confirm(a *attempt, conn *tls.Conn, role, peer, addr string) error {
	cs := conn.ConnectionState()
	binding, err := cs.ExportKeyingMaterial("EXPORTER-SnipLink-pair-v1", nil, 32)
	if err != nil {
		return err
	}
	code := ""
	if role == "host" {
		n, e := rand.Int(rand.Reader, big.NewInt(100000000))
		if e != nil {
			return e
		}
		code = fmt.Sprintf("%08d", n)
	}
	if !c.update(a, func(s *status) {
		if a.discoveryStop != nil {
			a.discoveryStop()
		}
		s.Devices = nil
		s.State = "confirm"
		s.Peer = peer
		s.Address = addr
		s.Error = ""
		if code != "" {
			s.Code = code[:4] + " " + code[4:]
		}
	}) {
		return context.Canceled
	}
	conn.SetDeadline(time.Now().Add(pairingTimeout))
	timeout := time.NewTimer(pairingTimeout)
	defer timeout.Stop()
	if role == "host" {
		key, e := pairProof(code, binding)
		if e != nil {
			return e
		}
		for tries := 0; tries < 3; tries++ {
			proof := <-readProof(conn)
			if proof == nil {
				return errConfirm
			}
			ok := subtle.ConstantTimeCompare(key[:16], proof)
			if _, err = conn.Write([]byte{byte(ok)}); err != nil {
				return errConfirm
			}
			if ok == 0 {
				continue
			}
			if !c.update(a, func(s *status) { s.Entered = true }) {
				return context.Canceled
			}
			// Any further data before consent is invalid. The joiner sends its
			// final acknowledgment only after verifying the host's return proof.
			ack := readProof(conn)
			select {
			case <-a.ctx.Done():
				return context.Canceled
			case <-timeout.C:
				return errConfirm
			case <-ack:
				return errConfirm
			case <-a.approved:
				if _, err = conn.Write(key[16:]); err != nil {
					return errConfirm
				}
				if !bytes.Equal(<-ack, []byte("SnipLink-pair-ok")) {
					return errConfirm
				}
				return nil
			}
		}
		return errAttempts
	}
	// Read concurrently with the user's input so a cancellation on the other
	// computer immediately dismisses this prompt as well.
	for tries := 0; tries < 3; tries++ {
		result := make(chan bool, 1)
		go func() {
			var b [1]byte
			if _, e := io.ReadFull(conn, b[:]); e != nil {
				close(result)
				return
			}
			result <- b[0] == 1
		}()
		select {
		case <-a.ctx.Done():
			return context.Canceled
		case <-timeout.C:
			return errConfirm
		case <-result:
			return errConfirm
		case code = <-a.approved:
		}
		key, e := pairProof(code, binding)
		if e != nil {
			return e
		}
		if _, err = conn.Write(key[:16]); err != nil {
			return errConfirm
		}
		valid, ok := <-result
		if !ok {
			return errConfirm
		}
		if !valid {
			if tries == 2 {
				return errAttempts
			}
			if !c.update(a, func(s *status) {
				s.State = "confirm"
				s.Error = fmt.Sprintf("配对码不正确，还可尝试 %d 次。", 2-tries)
			}) {
				return context.Canceled
			}
			continue
		}
		if subtle.ConstantTimeCompare(<-readProof(conn), key[16:]) != 1 {
			return errConfirm
		}
		_, err = conn.Write([]byte("SnipLink-pair-ok"))
		return err
	}
	return errAttempts
}

func exchange(conn net.Conn, b []byte) ([]byte, error) {
	if len(b) > 255 {
		return nil, errors.New("oversize handshake")
	}
	if _, err := conn.Write(append([]byte{byte(len(b))}, b...)); err != nil {
		return nil, err
	}
	var size [1]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return nil, err
	}
	buf := make([]byte, size[0])
	_, err := io.ReadFull(conn, buf)
	return buf, err
}

func (c *controller) authenticate(a *attempt, conn *tls.Conn, p *pairing, name string) error {
	conn.SetDeadline(time.Now().Add(7 * time.Second))
	if err := conn.HandshakeContext(a.ctx); err != nil {
		return err
	}
	cs := conn.ConnectionState()
	flag := byte(0)
	if p.Pin != "" {
		flag = 1
	}
	other, err := exchange(conn, append([]byte{flag}, []byte(name)...))
	if err != nil {
		return err
	}
	if len(other) < 2 || other[0] != flag {
		return errPin
	}
	peer := cleanName(string(other[1:]))
	addr, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
	if p.Pin == "" {
		if err = c.confirm(a, conn, p.Role, peer, addr); err != nil {
			return err
		}
		next := *p
		next.Pin = fingerprint(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
		next.Address = addr
		next.Peer = peer
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.current != a {
			return context.Canceled
		}
		if err := c.saveLocked(next); err != nil {
			return errPersist
		}
		*p = next
		c.st.Paired = true
		c.st.Code = ""
		c.st.Entered = false
		c.st.State = "reconnecting"
	}
	return nil
}

func (c *controller) connect(a *attempt, p pairing) (net.Conn, error) {
	if p.Role == "join" {
		ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
		defer cancel()
		d := net.Dialer{}
		// Network discovery can complete while a previous socket is still closing.
		for tries := 0; ; tries++ {
			conn, err := d.DialContext(ctx, "tcp4", net.JoinHostPort(p.Address, strconv.Itoa(c.port)))
			if err == nil || tries == 2 || ctx.Err() != nil {
				return conn, err
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(280 * time.Millisecond):
			}
		}
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: c.bind, Port: c.port})
	if err != nil {
		return nil, err
	}
	defer ln.Close()
	c.update(a, func(s *status) {
		if s.Error == bindMessage {
			s.Error = ""
		}
	})
	stop := context.AfterFunc(a.ctx, func() { ln.Close() })
	defer stop()

	for {
		conn, err := ln.AcceptTCP()
		if err != nil {
			return nil, err
		}
		ip := conn.RemoteAddr().(*net.TCPAddr).IP
		if ip.IsPrivate() || ip.IsLoopback() {
			return conn, nil
		}
		conn.Close()
	}
}

func (c *controller) session(a *attempt, raw net.Conn, p *pairing, name string) error {
	defer raw.Close()
	stop := context.AfterFunc(a.ctx, func() { raw.Close() })
	defer stop()
	cfg, err := tlsConfig(*p)
	if err != nil {
		return err
	}
	var conn *tls.Conn
	if p.Role == "host" {
		conn = tls.Server(raw, cfg)
	} else {
		conn = tls.Client(raw, cfg)
	}
	if err := c.authenticate(a, conn, p, name); err != nil {
		return err
	}
	return c.syncClipboard(a, conn, conn.ConnectionState().NegotiatedProtocol)
}

func (c *controller) run(a *attempt, p pairing, name string) {

	for a.ctx.Err() == nil {
		raw, err := c.connect(a, p)
		if err == nil {
			err = c.session(a, raw, &p, name)
		}
		c.mu.Lock()
		if c.current != a {
			c.mu.Unlock()
			return
		}
		if p.Pin == "" {
			message := "连接未成功，请确认两端在同一局域网，地址正确且防火墙允许 TCP 47321。"
			switch {
			case errors.Is(err, errPersist):
				message = "无法保存配对信息，请检查文件权限。"
			case errors.Is(err, errConfirm):
				message = "配对已取消或确认超时，请重新连接。"
			case errors.Is(err, errPin):
				message = "配对记录不一致，请在两台设备上解除原配对后重试。"
			case errors.Is(err, errAttempts):
				message = "配对码连续 3 次不正确，已取消配对。"
			case p.Role == "host" && c.st.State == "idle":
				if raw == nil {
					c.st.Error = bindMessage
				}
				c.mu.Unlock()
				if raw == nil {
					select {
					case <-a.ctx.Done():
						return
					case <-time.After(time.Second):
					}
				}
				continue
			}
			c.resetLocked(message)
			c.mu.Unlock()
			return
		}
		c.st.State = "reconnecting"
		c.st.Error = ""
		if errors.Is(err, errPin) {
			c.st.Error = "对方设备身份已变化，已阻止同步。请确认设备后再重新配对。"
		}
		if p.Role == "host" && raw == nil {
			c.st.Error = "无法监听 TCP 47321，正在重试。"
		}
		c.mu.Unlock()
		delay := 2 * time.Second
		if p.Role == "host" && raw != nil {
			delay = 200 * time.Millisecond
		}
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
