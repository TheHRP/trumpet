//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// timeLimit ends the whole test. `make e2e` gives go test longer, so that the
	// cleanup always runs.
	timeLimit = 10 * time.Minute
	// day is how long one of the binary's days takes.
	day = 4 * time.Second
	// portBlock is how many ports one run may use.
	portBlock = 50

	isolatedEnv = "TRUMPET_E2E_ISOLATED"
	binaryEnv   = "TRUMPET_E2E_BINARY"
	// logsEnv names a folder that gets every process's output while it runs.
	logsEnv = "TRUMPET_E2E_LOGS"
)

func TestMain(m *testing.M) {
	os.Exit(func() int {
		// Built outside the guard, because the go command may need the network.
		if os.Getenv(binaryEnv) == "" {
			folder, err := os.MkdirTemp("", "trumpet-e2e-binary-")
			if err != nil {
				return refuse(err)
			}
			defer os.RemoveAll(folder)
			binary := filepath.Join(folder, "trumpet")
			build := exec.Command("go", "build", "-tags", "e2e", "-o", binary, "../../cmd/trumpet")
			build.Env = append(os.Environ(), "CGO_ENABLED=0")
			if output, err := build.CombinedOutput(); err != nil {
				return refuse(fmt.Errorf("build trumpet: %w\n%s", err, output))
			}
			os.Setenv(binaryEnv, binary)
		}
		if isLinux && os.Getenv(isolatedEnv) == "" {
			code, err := isolate()
			if err != nil {
				return refuse(err)
			}
			return code
		}
		if err := openGuard(); err != nil {
			return refuse(fmt.Errorf("the network guard does not work: %w", err))
		}
		return m.Run()
	}())
}

func refuse(err error) int {
	fmt.Fprintln(os.Stderr, "e2e:", err)
	return 1
}

// world is one private swarm and the processes in it.
type world struct {
	t         *testing.T
	base      string
	start     time.Time
	ctx       context.Context
	env       []string
	epoch     time.Time
	processes []*process
	nextPort  int
}

func newWorld(t *testing.T) *world {
	// The resolved path, because the binary prints resolved paths.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeLimit)
	t.Cleanup(cancel)
	bootstrap, stop, err := swarm.NewE2ENode()
	if err != nil {
		t.Fatalf("start the DHT bootstrap node: %v", err)
	}
	t.Cleanup(stop)
	w := &world{t: t, base: base, start: time.Now(), ctx: ctx, epoch: time.Now(), nextPort: reservePorts(t)}
	if folder := os.Getenv(logsEnv); folder != "" {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w.env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "HOME=") }),
		"HOME="+filepath.Join(base, "home"),
		"TRUMPET_E2E_BOOTSTRAP="+bootstrap.String(),
		fmt.Sprintf("TRUMPET_E2E_EPOCH=%d", w.epoch.UnixNano()),
		"TRUMPET_E2E_DAY="+day.String())
	t.Cleanup(w.stopAll)
	return w
}

// step logs what comes next, with the time since the start.
func (w *world) step(format string, args ...any) {
	w.t.Helper()
	w.t.Logf("[%5.1fs] %s", time.Since(w.start).Seconds(), fmt.Sprintf(format, args...))
}

// realTime turns a time that the binary printed into the real time it stands for.
func (w *world) realTime(shown time.Time) time.Time {
	return w.epoch.Add(time.Duration(float64(shown.Sub(w.epoch)) * float64(day) / float64(24*time.Hour)))
}

// reservePorts returns the first of the ports for this run. Runs at the same time
// must not share any: a process that is stopped and started again needs its port
// back. Each run has portBlock ports, and holds the one before them until it ends.
// They are below the ports that systems give to outgoing connections.
func reservePorts(t *testing.T) int {
	const blocks = 200
	for i := range blocks {
		first := 20_000 + (os.Getpid()+i)%blocks*portBlock
		listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(first)))
		if err == nil {
			t.Cleanup(func() { listener.Close() })
			return first + 1
		}
	}
	t.Fatal("no free block of ports")
	return 0
}

// port returns a port that is free for TCP and UDP on 127.0.0.1.
func (w *world) port() string {
	for ; w.nextPort%portBlock != 0; w.nextPort++ {
		address := net.JoinHostPort("127.0.0.1", strconv.Itoa(w.nextPort))
		listener, err := net.Listen("tcp4", address)
		if err != nil {
			continue
		}
		listener.Close()
		conn, err := net.ListenPacket("udp4", address)
		if err != nil {
			continue
		}
		conn.Close()
		w.nextPort++
		return strconv.Itoa(w.nextPort - 1)
	}
	w.t.Fatal("no free port")
	return ""
}

// line is one line of a process's output and when it came.
type line struct {
	at   time.Time
	text string
}

// process is one running trumpet process.
type process struct {
	name    string
	command *exec.Cmd
	done    chan struct{} // closed when it has ended
	short   bool          // run started it, and reports its output

	log *os.File // nil without a log folder

	mu      sync.Mutex
	lines   []line
	partial []byte
	stopped bool // the test has told it to end
}

func (p *process) Write(output []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.partial = append(p.partial, output...)
	for {
		end := bytes.IndexByte(p.partial, '\n')
		if end < 0 {
			return len(output), nil
		}
		p.lines = append(p.lines, line{now, string(p.partial[:end])})
		if p.log != nil {
			fmt.Fprintf(p.log, "%s %s\n", now.Format("15:04:05.000"), p.partial[:end])
		}
		p.partial = p.partial[end+1:]
	}
}

// output returns the lines written so far.
func (p *process) output() []line {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.lines)
}

// find returns the last line that matches pattern, and its submatches.
func (p *process) find(pattern string) (found line, groups []string) {
	expression := regexp.MustCompile(pattern)
	for _, line := range slices.Backward(p.output()) {
		if groups := expression.FindStringSubmatch(line.text); groups != nil {
			return line, groups
		}
	}
	return line{}, nil
}

func (p *process) running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// launch starts trumpet and returns at once.
func (w *world) launch(name string, args ...string) *process {
	w.t.Helper()
	program, all := confined(os.Getenv(binaryEnv), args)
	p := &process{name: name, command: exec.Command(program, all...), done: make(chan struct{})}
	p.command.Dir, p.command.Env = w.base, w.env
	p.command.Stdout, p.command.Stderr = p, p
	if folder := os.Getenv(logsEnv); folder != "" {
		file := fmt.Sprintf("%02d-%s.log", len(w.processes), strings.NewReplacer(" ", "-", "/", "-").Replace(name))
		log, err := os.Create(filepath.Join(folder, file))
		if err != nil {
			w.t.Fatal(err)
		}
		p.log = log
	}
	if err := p.command.Start(); err != nil {
		p.log.Close()
		w.t.Fatalf("start %s: %v", name, err)
	}
	w.processes = append(w.processes, p)
	go func() {
		_ = p.command.Wait()
		p.log.Close() // a nil file only returns an error
		close(p.done)
	}()
	return p
}

// run runs a trumpet command to its end, which must be exit code 0, and returns
// its output.
func (w *world) run(args ...string) string {
	w.t.Helper()
	p := w.launch("trumpet "+strings.Join(args[:min(2, len(args))], " "), args...)
	p.mu.Lock()
	p.short, p.stopped = true, true // it ends by itself
	p.mu.Unlock()
	select {
	case <-p.done:
	case <-w.ctx.Done():
		w.t.Fatalf("%s did not end within the time limit", p.name)
	}
	var text strings.Builder
	for _, line := range p.output() {
		text.WriteString(line.text + "\n")
	}
	if code := p.command.ProcessState.ExitCode(); code != 0 {
		w.t.Fatalf("trumpet %s: exit code %d\n%s", strings.Join(args, " "), code, text.String())
	}
	return text.String()
}

func (p *process) signal(signal syscall.Signal) {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	_ = p.command.Process.Signal(signal)
}

// interrupt stops a process as a person would. It must end cleanly.
func (w *world) interrupt(p *process) {
	w.t.Helper()
	p.signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		w.t.Fatalf("%s did not stop within 30 seconds of the interrupt", p.name)
	}
	if code := p.command.ProcessState.ExitCode(); code != 0 {
		w.t.Fatalf("%s: exit code %d after an interrupt", p.name, code)
	}
}

func (w *world) kill(p *process) {
	p.signal(syscall.SIGKILL)
	<-p.done
}

// stopAll ends every process, by its process ID, and reports the output when the
// test has failed.
func (w *world) stopAll() {
	for _, p := range w.processes {
		if p.running() {
			w.kill(p)
		}
	}
	if !w.t.Failed() {
		return
	}
	for _, p := range w.processes {
		if p.short {
			continue
		}
		lines := p.output()
		const most = 60
		var text strings.Builder
		for _, line := range lines[max(0, len(lines)-most):] {
			fmt.Fprintf(&text, "%7.2f %s\n", line.at.Sub(w.start).Seconds(), line.text)
		}
		w.t.Logf("output of %s, process %d, the last %d of %d lines:\n%s", p.name, p.command.Process.Pid, min(most, len(lines)), len(lines), text.String())
	}
}

// wait polls until ready returns "", which means that nothing is missing. It fails
// the test when that takes longer than limit, or when a process dies meanwhile.
func (w *world) wait(what string, limit time.Duration, ready func() (missing string)) {
	w.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		missing := ready()
		if missing == "" {
			return
		}
		for _, p := range w.processes {
			p.mu.Lock()
			stopped := p.stopped
			p.mu.Unlock()
			if !stopped && !p.running() {
				w.t.Fatalf("while waiting for %s: %s ended by itself: %v", what, p.name, p.command.ProcessState)
			}
		}
		if w.ctx.Err() != nil || time.Now().After(deadline) {
			w.t.Fatalf("%s: not within %s (or the time limit of the test); still missing: %s", what, limit, missing)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// tree returns the SHA-256 of every file under dir, by slash-separated path.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		sum := sha256.Sum256(contents)
		files[filepath.ToSlash(relative)] = hex.EncodeToString(sum[:])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func sameTree(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("%s: the files differ from the source\n got: %v\nwant: %v", what, got, want)
	}
}

// diskUse returns the bytes of all files under dir. A file may go away meanwhile.
func diskUse(dir string) (total int64) {
	_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func exists(parts ...string) bool {
	_, err := os.Lstat(filepath.Join(parts...))
	return err == nil
}
