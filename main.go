// tunnel shares the Android devices plugged into one machine with adb on another,
// through a Cloudflare quick tunnel.
//
//	./tunnel                 on the machine with the phone: prints a URL
//	./tunnel <that URL>      on the other machine: adb now talks to the remote phone
package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/coder/websocket"
)

const adbServerAddress = "127.0.0.1:5037"

func main() {
	port := flag.Int("port", 5038, "local port to serve the remote adb on, next to the local adb server on 5037")
	flag.Parse()
	log.SetFlags(0)

	if flag.NArg() == 0 {
		share()
	} else {
		connect(flag.Arg(0), *port)
	}
}

// share runs on the machine with the phone.
func share() {
	adbPath := findOrDownload("adb")
	startADBServer := func() error { return exec.Command(adbPath, "start-server").Run() }
	if err := startADBServer(); err != nil {
		log.Fatalf("could not start adb: %v", err)
	}
	devices, _ := exec.Command(adbPath, "devices", "-l").Output()
	fmt.Print(string(devices))
	if !strings.Contains(strings.TrimPrefix(string(devices), "List of devices attached"), "device") {
		fmt.Println("No phone found yet. Plug it in by USB, enable USB debugging and accept the prompt on the phone.")
	}

	tokenBytes := make([]byte, 16)
	rand.Read(tokenBytes)
	token := hex.EncodeToString(tokenBytes)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	go http.Serve(listener, shareHandler(token, adbServerAddress, startADBServer))

	// An empty config, so ingress rules in an existing ~/.cloudflared/config.yml can't override --url.
	emptyConfig, err := os.CreateTemp("", "adb-tunnel-*.yml")
	if err != nil {
		log.Fatal(err)
	}
	emptyConfig.Close()
	defer os.Remove(emptyConfig.Name())
	cloudflared := exec.Command(findOrDownload("cloudflared"), "tunnel", "--config", emptyConfig.Name(), "--no-autoupdate", "--url", "http://"+listener.Addr().String())
	cloudflaredOutput, _ := cloudflared.StderrPipe()
	if err := cloudflared.Start(); err != nil {
		log.Fatalf("could not start cloudflared: %v", err)
	}
	tunnelURLPattern := regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)
	var cloudflaredLog strings.Builder
	tunnelURL := ""
	scanner := bufio.NewScanner(cloudflaredOutput)
	for tunnelURL == "" && scanner.Scan() {
		cloudflaredLog.WriteString(scanner.Text() + "\n")
		tunnelURL = tunnelURLPattern.FindString(scanner.Text())
	}
	var laterLog strings.Builder
	cloudflaredExited := make(chan struct{})
	go func() {
		for scanner.Scan() {
			laterLog.WriteString(scanner.Text() + "\n")
		}
		close(cloudflaredExited)
	}()
	failWithCloudflaredLog := func() {
		<-cloudflaredExited
		cloudflared.Wait()
		log.Fatalf("cloudflared stopped:\n%s%s", cloudflaredLog.String(), laterLog.String())
	}
	if tunnelURL != "" {
		fmt.Println("Waiting for the tunnel to become reachable...")
		// Our handler answers 404 to a wrong token, which proves the whole path works.
		for reachable := false; !reachable; {
			select {
			case <-cloudflaredExited:
				failWithCloudflaredLog()
			case <-time.After(time.Second):
			}
			response, err := dialOptions.HTTPClient.Get(tunnelURL + "/reachability-check")
			if err == nil {
				response.Body.Close()
				reachable = response.StatusCode == http.StatusNotFound
			}
		}
		fmt.Printf("\nSharing. Send this to the person who will connect:\n\n    ./tunnel %s/%s\n\nKeep this window open. Press Ctrl+C to stop.\n", tunnelURL, token)
	}
	failWithCloudflaredLog()
}

func shareHandler(token string, adbAddress string, startADBServer func() error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.URL.Path), []byte("/"+token)) != 1 {
			http.NotFound(w, r)
			return
		}
		webSocket, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		// A remote adb whose version differs from ours kills our server, so start it again.
		adbConnection, err := net.Dial("tcp", adbAddress)
		if err != nil && startADBServer() == nil {
			adbConnection, err = net.Dial("tcp", adbAddress)
		}
		if err != nil {
			webSocket.Close(websocket.StatusInternalError, "adb server unreachable")
			return
		}
		pipe(websocket.NetConn(r.Context(), webSocket, websocket.MessageBinary), adbConnection)
	})
}

// connect runs on the machine that drives the phone.
func connect(tunnelURL string, port int) {
	webSocketURL := strings.Replace(strings.Replace(tunnelURL, "https://", "wss://", 1), "http://", "ws://", 1)

	// A new quick tunnel can take a few seconds to become reachable.
	testConnection, _, err := websocket.Dial(context.Background(), webSocketURL, dialOptions)
	for attempt := 0; err != nil && attempt < 10; attempt++ {
		time.Sleep(2 * time.Second)
		testConnection, _, err = websocket.Dial(context.Background(), webSocketURL, dialOptions)
	}
	if err != nil {
		log.Fatalf("could not reach %s: %v", tunnelURL, err)
	}
	testConnection.Close(websocket.StatusNormalClosure, "")

	address := fmt.Sprintf("127.0.0.1:%d", port)
	listener, err := net.Listen("tcp", address)
	if err != nil {
		// Usually our own adb server, which would otherwise hide the remote one.
		exec.Command("adb", "-P", fmt.Sprint(port), "kill-server").Run()
		listener, err = net.Listen("tcp", address)
	}
	if err != nil {
		log.Fatalf("could not listen on %s: %v", address, err)
	}
	go serveRemoteADB(listener, webSocketURL)

	fmt.Printf("Connected. adb on port %d now talks to the remote machine:\n", port)
	devices, _ := exec.Command("adb", "-P", fmt.Sprint(port), "devices", "-l").CombinedOutput()
	fmt.Print(string(devices))
	fmt.Printf("\nUse it with `adb -P %d …`, or `export ANDROID_ADB_SERVER_PORT=%d` in a shell. Local adb on 5037 is untouched.\nKeep this window open. Press Ctrl+C to stop.\n", port, port)
	select {}
}

// A tunnel looked up before it existed stays "no such host" in the system's DNS cache for
// minutes, so fall back to asking Cloudflare's resolver directly.
var dialOptions = &websocket.DialOptions{HTTPClient: &http.Client{Transport: &http.Transport{
	DialContext: func(dialContext context.Context, network, address string) (net.Conn, error) {
		connection, err := (&net.Dialer{}).DialContext(dialContext, network, address)
		var dnsError *net.DNSError
		if errors.As(err, &dnsError) {
			cloudflareResolver := &net.Resolver{PreferGo: true, Dial: func(resolverContext context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(resolverContext, network, "1.1.1.1:53")
			}}
			return (&net.Dialer{Resolver: cloudflareResolver}).DialContext(dialContext, network, address)
		}
		return connection, err
	},
}}}

func serveRemoteADB(listener net.Listener, webSocketURL string) {
	for {
		localConnection, err := listener.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go func() {
			connectionContext, cancel := context.WithCancel(context.Background())
			defer cancel()
			webSocket, _, err := websocket.Dial(connectionContext, webSocketURL, dialOptions)
			if err != nil {
				log.Printf("could not reach the tunnel: %v", err)
				localConnection.Close()
				return
			}
			// Keeps idle connections such as `adb shell` from being dropped by Cloudflare.
			go func() {
				for range time.Tick(20 * time.Second) {
					if webSocket.Ping(connectionContext) != nil {
						return
					}
				}
			}()
			pipe(localConnection, websocket.NetConn(connectionContext, webSocket, websocket.MessageBinary))
		}()
	}
}

func pipe(first, second net.Conn) {
	done := make(chan struct{}, 2)
	go func() { io.Copy(first, second); done <- struct{}{} }()
	go func() { io.Copy(second, first); done <- struct{}{} }()
	<-done
	first.Close()
	second.Close()
}

// findOrDownload returns the installed tool, or downloads it into the user cache directory.
func findOrDownload(tool string) string {
	if path, err := exec.LookPath(tool); err == nil {
		return path
	}
	executableSuffix := ""
	if runtime.GOOS == "windows" {
		executableSuffix = ".exe"
	}
	cacheDirectory, err := os.UserCacheDir()
	if err != nil {
		log.Fatal(err)
	}
	directory := filepath.Join(cacheDirectory, "adb-tunnel")

	var path, url string
	if tool == "adb" {
		path = filepath.Join(directory, "platform-tools", "adb"+executableSuffix)
		url = "https://dl.google.com/android/repository/platform-tools-latest-" + runtime.GOOS + ".zip"
	} else {
		path = filepath.Join(directory, "cloudflared"+executableSuffix)
		url = "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-" + runtime.GOOS + "-" + runtime.GOARCH
		if runtime.GOOS == "darwin" {
			url += ".tgz"
		} else {
			url += executableSuffix
		}
	}
	if _, err := os.Stat(path); err == nil {
		return path
	}

	fmt.Printf("Downloading %s...\n", tool)
	response, err := http.Get(url)
	if err != nil {
		log.Fatalf("could not download %s: %v", tool, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		log.Fatalf("could not download %s from %s: %v %s", tool, url, err, response.Status)
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		log.Fatal(err)
	}

	switch {
	case strings.HasSuffix(url, ".zip"):
		err = unzip(body, directory)
	case strings.HasSuffix(url, ".tgz"):
		err = extractFromTarGz(body, tool, path)
	default:
		err = os.WriteFile(path, body, 0o755)
	}
	if err != nil {
		log.Fatalf("could not unpack %s: %v", tool, err)
	}
	return path
}

func unzip(archive []byte, directory string) error {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return err
	}
	for _, file := range reader.File {
		path := filepath.Join(directory, file.Name)
		if !strings.HasPrefix(path, filepath.Clean(directory)+string(os.PathSeparator)) {
			return fmt.Errorf("unexpected path in archive: %s", file.Name)
		}
		if file.FileInfo().IsDir() {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		contents, err := file.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(contents)
		contents.Close()
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, data, file.Mode()|0o600); err != nil {
			return err
		}
	}
	return nil
}

func extractFromTarGz(archive []byte, name string, path string) error {
	gzipReader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return err
	}
	tarReader := tar.NewReader(gzipReader)
	for {
		header, err := tarReader.Next()
		if err != nil {
			return fmt.Errorf("%s not found in archive: %w", name, err)
		}
		if filepath.Base(header.Name) == name {
			data, err := io.ReadAll(tarReader)
			if err != nil {
				return err
			}
			return os.WriteFile(path, data, 0o755)
		}
	}
}
