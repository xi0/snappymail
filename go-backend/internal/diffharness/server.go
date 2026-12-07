package diffharness

// Starting the backends the harness replays against: the Go binary built from
// go-backend/ and (best effort) the PHP backend via php -S.

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

// startupTimeout is how long a backend may take to answer its first request.
const startupTimeout = 20 * time.Second

// Server is one running backend.
type Server struct {
	// URL is the base URL ("http://127.0.0.1:<port>").
	URL string

	command  *exec.Cmd
	log      *bytes.Buffer
	tempDir  string
	cleanups []func()
}

// Adopt registers a cleanup Stop runs after the backend was terminated: the
// prepared install tree and data folder of a backend the harness started.
func (s *Server) Adopt(cleanup func()) {
	if nil == s || nil == cleanup {
		return
	}
	s.cleanups = append(s.cleanups, cleanup)
}

// Log is the captured standard output/error of the backend.
func (s *Server) Log() string {
	if nil == s || nil == s.log {
		return ""
	}
	return s.log.String()
}

// Stop terminates the backend and removes its temporary files.
func (s *Server) Stop() {
	if nil == s {
		return
	}

	if nil != s.command && nil != s.command.Process {
		_ = s.command.Process.Signal(os.Interrupt)

		done := make(chan struct{})
		go func() {
			_ = s.command.Wait()
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = s.command.Process.Kill()
			<-done
		}
	}

	if "" != s.tempDir {
		_ = os.RemoveAll(s.tempDir)
	}

	for _, cleanup := range s.cleanups {
		cleanup()
	}
	s.cleanups = nil
}

// ModuleRoot is the go-backend module directory of this package.
func ModuleRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("cannot resolve the harness source path")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(file))), nil
}

// StartGo builds go-backend/ and runs it against root/data.
//
// root is the install tree (APP_INDEX_ROOT_PATH), so it has to be the
// repository root: the index page, the themes and the static assets are read
// from snappymail/v/<version>/ below it.
func StartGo(moduleRoot, root, data string) (*Server, error) {
	tempDir, err := os.MkdirTemp("", "snappymail-go-*")
	if nil != err {
		return nil, fmt.Errorf("create build folder: %w", err)
	}

	binary := filepath.Join(tempDir, "go-backend")

	build := exec.Command("go", "build", "-trimpath", "-o", binary, ".")
	build.Dir = moduleRoot
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); nil != err {
		_ = os.RemoveAll(tempDir)
		return nil, fmt.Errorf("go build: %w\n%s", err, output)
	}

	port, err := freePort()
	if nil != err {
		_ = os.RemoveAll(tempDir)
		return nil, err
	}

	command := exec.Command(binary,
		"-port", strconv.Itoa(port),
		"-root", root,
		"-data", data,
		"-log-file", "stderr",
	)

	server := &Server{
		URL:     "http://127.0.0.1:" + strconv.Itoa(port),
		command: command,
		log:     &bytes.Buffer{},
		tempDir: tempDir,
	}
	command.Stdout = server.log
	command.Stderr = server.log

	if err := command.Start(); nil != err {
		server.Stop()
		return nil, fmt.Errorf("start go-backend: %w", err)
	}

	if err := server.waitReady(); nil != err {
		server.Stop()
		return nil, err
	}

	return server, nil
}

// StartPHP runs a PHP backend through the built-in development server.
//
// root has to be a `php -S`-servable install tree: PreparePHPInstallTree()
// copies the version root and writes the include.php that points
// APP_DATA_FOLDER_PATH at the prepared data folder.
func StartPHP(root string) (*Server, error) {
	phpPath, err := exec.LookPath("php")
	if nil != err {
		return nil, fmt.Errorf("php is not installed")
	}

	port, err := freePort()
	if nil != err {
		return nil, err
	}

	command := exec.Command(phpPath, "-S", "127.0.0.1:"+strconv.Itoa(port), "-t", root)

	server := &Server{
		URL:     "http://127.0.0.1:" + strconv.Itoa(port),
		command: command,
		log:     &bytes.Buffer{},
	}
	command.Stdout = server.log
	command.Stderr = server.log

	if err := command.Start(); nil != err {
		return nil, fmt.Errorf("start php -S: %w", err)
	}

	if err := server.waitReady(); nil != err {
		server.Stop()
		return nil, err
	}

	return server, nil
}

// waitReady polls the Ping endpoint until the backend answers.
func (s *Server) waitReady() error {
	jar, _ := cookiejar.New(nil)
	client := replayClient(jar)
	deadline := time.Now().Add(startupTimeout)

	var lastErr error
	for time.Now().Before(deadline) {
		response, err := client.Get(s.URL + "/?/Ping/0/")
		if nil == err {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()

			if http.StatusOK == response.StatusCode {
				return nil
			}
			lastErr = fmt.Errorf("ping answered %d", response.StatusCode)
		} else {
			lastErr = err
		}

		time.Sleep(100 * time.Millisecond)
	}

	return fmt.Errorf("%s did not become ready: %v\n%s", s.URL, lastErr, s.Log())
}

// freePort reserves a TCP port and releases it again for the backend to bind.
func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if nil != err {
		return 0, fmt.Errorf("reserve a port: %w", err)
	}
	defer func() {
		_ = listener.Close()
	}()

	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("unexpected listener address %s", listener.Addr())
	}

	return address.Port, nil
}
