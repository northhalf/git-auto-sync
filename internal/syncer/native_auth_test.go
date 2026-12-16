package syncer

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// @description    Verifies lfsAuthenticateSSH aborts promptly when the peer stalls the SSH handshake.
//
// @param           t  "test handle used to run a stalled TCP listener and assert context cancellation"
func Test_LFSAuthenticateSSH_RespectsContextTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr == nil {
			accepted <- conn
		}
	}()
	defer func() {
		select {
		case c := <-accepted:
			_ = c.Close()
		default:
		}
	}()

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	pemBlock, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	privPEM := string(pem.EncodeToMemory(pemBlock))

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, _, authErr := lfsAuthenticateSSH(
		ctx,
		"ssh://git@"+ln.Addr().String()+"/owner/repo.git",
		&Credentials{PrivateKeyPEM: privPEM},
		"",
		false,
		"upload",
	)
	elapsed := time.Since(start)

	if authErr == nil {
		t.Fatal("expected error from stalled SSH peer, got nil")
	}
	if !errors.Is(authErr, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", authErr)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("lfsAuthenticateSSH took too long (%v); timeout/cancel did not unblock SSH dial", elapsed)
	}
}
