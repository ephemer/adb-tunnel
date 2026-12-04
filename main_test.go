package main

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTunnelCarriesBytesBothWaysAndRejectsWrongToken(t *testing.T) {
	fakeADBServer, _ := net.Listen("tcp", "127.0.0.1:0")
	go func() {
		for {
			connection, err := fakeADBServer.Accept()
			if err != nil {
				return
			}
			go io.Copy(connection, connection)
		}
	}()
	shareServer := httptest.NewServer(shareHandler("secret", fakeADBServer.Addr().String(), func() error { return nil }))
	defer shareServer.Close()

	if response, _ := http.Get(shareServer.URL + "/wrong"); response.StatusCode != http.StatusNotFound {
		t.Fatalf("wrong token got status %d", response.StatusCode)
	}

	localListener, _ := net.Listen("tcp", "127.0.0.1:0")
	go serveRemoteADB(localListener, strings.Replace(shareServer.URL, "http://", "ws://", 1)+"/secret")

	connection, err := net.Dial("tcp", localListener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	message := bytes.Repeat([]byte("adb"), 100_000)
	go connection.Write(message)
	echoed := make([]byte, len(message))
	if _, err := io.ReadFull(connection, echoed); err != nil || !bytes.Equal(echoed, message) {
		t.Fatalf("echo mismatch: %v", err)
	}
}
