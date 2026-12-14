package main

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const writers = 8

// version returns the only valid content for one version of a key, so a reader
// can tell exactly which version it got and whether it is whole.
func version(key string, n int) string {
	line := fmt.Sprintf("%s:%d\n", key, n)
	return strings.Repeat(line, 1+(n*7919)%60_000)
}

func buildServer(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bskystore")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func startServer(t *testing.T, bin, data string) (*exec.Cmd, string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(bin, "-addr", addr, "-data", data, "-min-free", "0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for range 200 {
		if conn, err := net.Dial("tcp", addr); err == nil {
			conn.Close()
			return cmd, "http://" + addr
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("server did not start")
	return nil, ""
}

func putObject(url, body string) (int, error) {
	req, err := http.NewRequest("PUT", url, strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	io.Copy(io.Discard, res.Body)
	return res.StatusCode, nil
}

// TestKillNine overwrites objects nonstop, kills the server with SIGKILL at a
// random moment, restarts it, and checks that nothing acknowledged was lost.
func TestKillNine(t *testing.T) {
	bin, data := buildServer(t), t.TempDir()
	rounds := 20
	if testing.Short() {
		rounds = 3
	}
	var last [writers]int // version known to be stored for each key; 0 is none
	acked, interrupted, landed := 0, 0, 0

	for round := range rounds {
		cmd, url := startServer(t, bin, data)
		if round == 0 {
			if status, err := putObject(url+"/bkt", ""); err != nil || status != 200 {
				t.Fatalf("create bucket: %d, %v", status, err)
			}
		}
		before := last
		var wg sync.WaitGroup
		for i := range writers {
			wg.Go(func() {
				key := fmt.Sprintf("k%d", i)
				for {
					status, err := putObject(url+"/bkt/"+key, version(key, last[i]+1))
					if err != nil {
						return // the server was killed
					}
					if status != 200 {
						t.Errorf("PUT %s: status %d", key, status)
						return
					}
					last[i]++
				}
			})
		}
		time.Sleep(time.Duration(50+rand.IntN(300)) * time.Millisecond)
		cmd.Process.Kill()
		cmd.Wait()
		wg.Wait()
		http.DefaultTransport.(*http.Transport).CloseIdleConnections()

		leftovers, _ := os.ReadDir(filepath.Join(data, "tmp"))
		interrupted += len(leftovers)

		cmd, url = startServer(t, bin, data)
		if files, _ := os.ReadDir(filepath.Join(data, "tmp")); len(files) != 0 {
			t.Errorf("round %d: tmp not cleaned: %d files", round, len(files))
		}
		for i := range writers {
			acked += last[i] - before[i]
			found := storedVersion(t, url, fmt.Sprintf("k%d", i), last[i])
			landed += found - last[i]
			last[i] = found
		}
		cmd.Process.Kill()
		cmd.Wait()
		http.DefaultTransport.(*http.Transport).CloseIdleConnections()
		if t.Failed() {
			t.Fatalf("stopping after round %d", round)
		}
	}
	t.Logf("%d rounds: %d acknowledged PUTs all survived; %d uploads were cut off before commit, %d committed just before the reply",
		rounds, acked, interrupted, landed)
	if acked == 0 || interrupted == 0 {
		t.Error("the kills never hit an upload, so this run proved nothing")
	}
}

// storedVersion checks that a key holds its last acknowledged version, or the
// one that was in flight when the server died, and returns which.
func storedVersion(t *testing.T, url, key string, acked int) int {
	t.Helper()
	res, err := http.Get(url + "/bkt/" + key)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Errorf("%s: %v", key, err)
		return acked
	}
	if res.StatusCode == 404 && acked == 0 {
		return 0
	}
	sum := md5.Sum(body)
	if res.StatusCode != 200 || res.Header.Get("ETag") != `"`+hex.EncodeToString(sum[:])+`"` {
		t.Errorf("%s: status %d, ETag %s", key, res.StatusCode, res.Header.Get("ETag"))
		return acked
	}
	for _, n := range []int{acked, acked + 1} {
		if n > 0 && string(body) == version(key, n) {
			return n
		}
	}
	t.Errorf("%s: want version %d or %d, got %d bytes starting %.20q", key, acked, acked+1, len(body), body)
	return acked
}

func TestGracefulShutdownFinishesUploads(t *testing.T) {
	bin, data := buildServer(t), t.TempDir()
	cmd, url := startServer(t, bin, data)
	if _, err := putObject(url+"/bkt", ""); err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("PUT", url+"/bkt/k", pr)
	req.ContentLength = 10
	status := make(chan int, 1)
	go func() {
		res, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			status <- -1
			return
		}
		res.Body.Close()
		status <- res.StatusCode
	}()
	pw.Write([]byte("first"))
	time.Sleep(100 * time.Millisecond)
	cmd.Process.Signal(os.Interrupt)
	time.Sleep(100 * time.Millisecond)
	pw.Write([]byte("later"))
	pw.Close()
	if got := <-status; got != 200 {
		t.Errorf("upload in progress got %d, want 200", got)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("exit: %v", err)
	}
}
