package main

// End-to-end tests of the subprocess contract: the real binary is run.

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gollmd")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "gollmd.exe")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func configFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func exitCode(t *testing.T, args ...string) int {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Env = append(os.Environ(), "GOLLM_CONFIG=")
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0
}

func TestExitCodes(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	good := configFile(t, "providers: {}\n")
	for name, tc := range map[string]struct {
		want int
		args []string
	}{
		"no config":        {2, nil},
		"unknown flag":     {2, []string{"--nope"}},
		"missing file":     {2, []string{"--config", "/does/not/exist"}},
		"invalid config":   {2, []string{"--config", configFile(t, "nope: 1\n")}},
		"missing env file": {2, []string{"--config", good, "--env-file", "/does/not/exist"}},
		"invalid env file": {2, []string{"--config", good, "--env-file", configFile(t, "not a pair\n")}},
		"help":             {0, []string{"--help"}},
		"port in use":      {1, []string{"--config", good, "--listen", busy.Addr().String()}},
		// Exit 1, not 2: the flag is known and only the port fails.
		"access log": {1, []string{"--config", good, "--access-log", "--listen", busy.Addr().String()}},
	} {
		if got := exitCode(t, tc.args...); got != tc.want {
			t.Errorf("%s: exit %d, want %d", name, got, tc.want)
		}
	}
}

// SIGTERM must let requests in flight finish, then exit 0.
func TestReadyReloadAndGracefulShutdown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix signals")
	}
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "data: one\n")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "data: two\n")
	}))
	defer up.Close()
	path := configFile(t, "providers:\n  p: {base_url: "+up.URL+"}\n")

	cmd := exec.Command(binary, "--listen", "127.0.0.1:0")
	cmd.Env = append(os.Environ(), "GOLLM_CONFIG="+path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var ready struct {
		Event, Address string
		Port, PID      int
	}
	if err := json.Unmarshal([]byte(line), &ready); err != nil || ready.Event != "ready" ||
		ready.Port == 0 || ready.PID != cmd.Process.Pid {
		t.Fatalf("ready line: %s", line)
	}
	base := "http://" + ready.Address

	os.WriteFile(path, []byte("providers:\n  p: {base_url: "+up.URL+"}\naliases:\n  added: {targets: [{provider: p, model: m}]}\n"), 0o600)
	cmd.Process.Signal(syscall.SIGHUP)
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, err := http.Get(base + "/v1/models")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if strings.Contains(string(b), "added") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("SIGHUP did not reload")
		}
		time.Sleep(20 * time.Millisecond)
	}

	res, err := http.Post(base+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"added","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	br := bufio.NewReader(res.Body)
	br.ReadString('\n')
	cmd.Process.Signal(syscall.SIGTERM)
	time.Sleep(200 * time.Millisecond)
	close(release)
	if rest, err := io.ReadAll(br); err != nil || string(rest) != "data: two\n" {
		t.Errorf("stream cut by SIGTERM: %q %v", rest, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("exit: %v", err)
	}
}

// Keys can come from a file: the gateway key here is set only there.
func TestEnvFile(t *testing.T) {
	cfg := configFile(t, "server: {api_key_env: ENVFILE_GATEWAY_KEY}\n")
	env := configFile(t, "# keys\nENVFILE_GATEWAY_KEY=\"from-file\"\n")

	cmd := exec.Command(binary, "--config", cfg, "--env-file", env, "--listen", "127.0.0.1:0")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var ready struct{ Address string }
	if err := json.Unmarshal([]byte(line), &ready); err != nil {
		t.Fatal(err)
	}

	for key, want := range map[string]int{"": 401, "wrong": 401, "from-file": 200} {
		req, _ := http.NewRequest("GET", "http://"+ready.Address+"/v1/models", nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("key %q: %d, want %d", key, res.StatusCode, want)
		}
	}
}
