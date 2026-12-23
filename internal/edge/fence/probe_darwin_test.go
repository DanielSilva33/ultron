package fence

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The test binary is its own probe: `fence.test probe OP ARG...` tries one
// thing after another inside the fence and prints "ok ..." or "err <the
// error>" for each.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "probe" {
		ops := [][]string{nil}
		for _, a := range os.Args[2:] {
			if a == probeSep {
				ops = append(ops, nil)
				continue
			}
			ops[len(ops)-1] = append(ops[len(ops)-1], a)
		}
		for _, op := range ops {
			out, err := probe(op[0], op[1:])
			line := "ok " + out
			if err != nil {
				line = "err " + err.Error()
			}
			fmt.Println(strings.ReplaceAll(line, "\n", " "))
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// probeSep parts the ops of one start: a start of the race-built binary
// costs a second.
const probeSep = "::"

func probe(op string, a []string) (string, error) {
	switch op {
	case "mkdir":
		return "", os.Mkdir(a[0], 0o700)
	case "read":
		b, err := os.ReadFile(a[0])
		return strings.TrimSpace(string(b)), err
	case "stat":
		_, err := os.Stat(a[0])
		return "", err
	case "list":
		es, err := os.ReadDir(a[0])
		return fmt.Sprint(len(es)), err
	case "write":
		return "", os.WriteFile(a[0], []byte("written\n"), 0o600)
	case "remove":
		return "", os.Remove(a[0])
	case "link":
		return "", os.Link(a[0], a[1])
	case "symlink":
		return "", os.Symlink(a[0], a[1])
	case "rename":
		return "", os.Rename(a[0], a[1])
	case "clone": // clonefileat(2), which cp -c would quietly turn into a copy
		src, _ := syscall.BytePtrFromString(a[0])
		dst, _ := syscall.BytePtrFromString(a[1])
		fdcwd := -2
		if _, _, e := syscall.Syscall6(462, uintptr(fdcwd), uintptr(unsafe.Pointer(src)), uintptr(fdcwd), uintptr(unsafe.Pointer(dst)), 0, 0); e != 0 {
			return "", e
		}
		return "", nil
	case "procargs": // KERN_PROCARGS2: the argv and environment of a pid
		pid, _ := strconv.Atoi(a[0])
		mib := [3]int32{1, 49, int32(pid)}
		buf := make([]byte, 1<<20)
		n := uintptr(len(buf))
		if _, _, e := syscall.Syscall6(202, uintptr(unsafe.Pointer(&mib[0])), 3, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)), 0, 0); e != 0 {
			return "", e
		}
		if bytes.Contains(buf[:n], []byte(a[1])) {
			return "holds " + a[1], nil
		}
		return "nothing of it", nil
	case "kill":
		pid, _ := strconv.Atoi(a[0])
		return "", syscall.Kill(pid, syscall.SIGTERM)
	case "session": // whose terminal session this process is in
		if sid, _, e := syscall.Syscall(syscall.SYS_GETSID, 0, 0, 0); e != 0 {
			return "", e
		} else if int(sid) != os.Getpid() {
			return "another's", nil
		}
		return "its own", nil
	case "sleep":
		time.Sleep(2 * time.Minute)
		return "", nil
	case "page": // serve one page on a[0], then have the browser a[1] print it
		l, err := net.Listen("tcp", a[0])
		if err != nil {
			return "", err
		}
		defer l.Close()
		go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "<!doctype html><title>t</title><p id=x></p><script>x.textContent = 'rendered-' + (40 + 2)</script>")
		}))
		cmd := exec.Command(a[1], "--no-sandbox", "--disable-gpu", "--user-data-dir="+os.Getenv("TMPDIR")+"/ud", "--dump-dom", "http://"+a[0]+"/")
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(errb.String()))
		}
		if !strings.Contains(out.String(), "rendered-42") {
			return "", fmt.Errorf("the page came out as %q", out.String())
		}
		return "rendered-42", nil
	case "exec":
		b, err := exec.Command(a[0], a[1:]...).CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(b)))
		}
		return strings.TrimSpace(string(b)), err
	case "accept": // bind, then wait for one connection from outside
		l, err := net.Listen("tcp", a[0])
		if err != nil {
			return "", err
		}
		defer l.Close()
		l.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
		c, err := l.Accept()
		if err != nil {
			return "", err
		}
		defer c.Close()
		return "accepted " + c.LocalAddr().String(), nil
	case "connect":
		c, err := net.DialTimeout("tcp", a[0], 2*time.Second)
		if err == nil {
			c.Close()
		}
		return "", err
	case "unix":
		c, err := net.DialTimeout("unix", a[0], 2*time.Second)
		if err == nil {
			c.Close()
		}
		return "", err
	case "listen-unix":
		l, err := net.Listen("unix", a[0])
		if err == nil {
			l.Close()
		}
		return "", err
	case "serve": // bind, then connect to itself and accept
		l, err := net.Listen("tcp", a[0])
		if err != nil {
			return "", err
		}
		defer l.Close()
		got := make(chan error, 1)
		go func() {
			c, err := l.Accept()
			if err == nil {
				c.Close()
			}
			got <- err
		}()
		c, err := net.DialTimeout("tcp", l.Addr().String(), 2*time.Second)
		if err != nil {
			return "", fmt.Errorf("bound, then: %w", err)
		}
		c.Close()
		return "", <-got
	}
	return "", fmt.Errorf("probe: unknown op %q", op)
}
