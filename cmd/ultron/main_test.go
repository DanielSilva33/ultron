package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// privateWordsPath is from before TestMain moved the home.
var privateWordsPath string

// TestMain gives the package a scratch home and a brain nobody listens on:
// a test that forgets to set its own reads no real token and posts nothing.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == fenceChildArg {
		os.Exit(fenceChild(os.Args[2:]))
	}
	disabledJobs = func() (string, error) { return "", nil }
	if os.Getenv("ULTRON_TEST_INSTALL_ARGS") != "" { // a child of TestInstallWatch: the home is its parent's
		os.Exit(m.Run())
	}
	home, err := os.MkdirTemp("", "ultron-cmd-test-")
	if err != nil {
		panic(err)
	}
	privateWordsPath = wordsPath()
	os.Setenv("ULTRON_HOME", home)
	os.Setenv("ULTRON_BRAIN_URL", "http://127.0.0.1:1")
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}

var (
	fixtureBearer = regexp.MustCompile(`^Bearer ult_[a-z]+_test$`)
	bearerClass   = regexp.MustCompile(`^Bearer ult_([a-z]+)_`)
)

// bearerOf is the Authorization a stub brain saw, fit for a failure
// message: a fixture token as it is, of any other value only the class.
func bearerOf(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if h == "" || fixtureBearer.MatchString(h) {
		return h
	}
	class := "unknown"
	if m := bearerClass.FindStringSubmatch(h); m != nil {
		class = m[1]
	}
	return "a bearer of class " + class + " that is no fixture"
}

// ULT-A1 L4.
func TestThePackageHomeIsScratch(t *testing.T) {
	home, err := config.Home()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Base(home), "ultron-cmd-test-") {
		t.Errorf("a test that sets no home of its own uses %s", home)
	}
	if u := os.Getenv("ULTRON_BRAIN_URL"); u != "http://127.0.0.1:1" {
		t.Errorf("a test that names no brain talks to %q", u)
	}
}

// ULT-A1 L4: a failure message never holds a token that is not a fixture.
func TestStubsRecordNoRealBearer(t *testing.T) {
	for header, want := range map[string]string{
		"":                      "",
		"Bearer ult_agent_test": "Bearer ult_agent_test",
		"Bearer ult_edge_" + strings.Repeat("Zq9", 14): "a bearer of class edge that is no fixture",
		"Bearer " + strings.Repeat("Zq9", 14):          "a bearer of class unknown that is no fixture",
	} {
		r, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:1", nil)
		r.Header.Set("Authorization", header)
		if got := bearerOf(r); got != want {
			t.Errorf("recorded %d byte(s), want %q", len(got), want)
		}
	}
	// These compare the header in place and print nothing of it.
	inPlace := []string{"main_test.go", "init_test.go", "doctor_harvest_test.go"}
	files, err := filepath.Glob("*_test.go")
	if err != nil || len(files) < 10 {
		t.Fatalf("%d test files, %v: the scan is blind", len(files), err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), `.Get("Author`+`ization")`); n > 0 && !slices.Contains(inPlace, f) {
			t.Errorf("%s reads the Authorization header %d time(s): record bearerOf(r)", f, n)
		}
	}
}
