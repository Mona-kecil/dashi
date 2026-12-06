package api

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func redisFirstReply(t *testing.T, networks []string) string {
	t.Helper()
	cfg := &config.Config{}
	cfg.RemoteManagement.TrustedNetworks = networks
	cfg.RemoteManagement.SecretKey = "test-secret"
	s := &Server{cfg: cfg, mgmt: management.NewHandler(cfg, "", nil)}
	s.managementRoutesEnabled.Store(true)

	listener, errListen := net.Listen("tcp", "127.0.0.1:0")
	if errListen != nil {
		t.Fatal(errListen)
	}
	defer listener.Close()
	go func() {
		conn, errAccept := listener.Accept()
		if errAccept == nil {
			s.handleRedisConnection(conn, nil)
		}
	}()

	conn, errDial := net.Dial("tcp", listener.Addr().String())
	if errDial != nil {
		t.Fatal(errDial)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, errWrite := conn.Write([]byte("*1\r\n$4\r\nPING\r\n")); errWrite != nil {
		t.Fatal(errWrite)
	}
	line, errRead := bufio.NewReader(conn).ReadString('\n')
	if errRead != nil {
		t.Fatal(errRead)
	}
	return strings.TrimSpace(line)
}

func TestRedisQueueTrustedNetworksSkipAuth(t *testing.T) {
	if got := redisFirstReply(t, nil); !strings.HasPrefix(got, "-NOAUTH") {
		t.Fatalf("empty trusted-networks reply = %q, want NOAUTH", got)
	}
	if got := redisFirstReply(t, []string{"127.0.0.1/32"}); strings.HasPrefix(got, "-NOAUTH") {
		t.Fatalf("trusted client reply = %q, want it past authentication", got)
	}
	if got := redisFirstReply(t, []string{"100.64.0.0/10"}); !strings.HasPrefix(got, "-NOAUTH") {
		t.Fatalf("untrusted client reply = %q, want NOAUTH", got)
	}
}
