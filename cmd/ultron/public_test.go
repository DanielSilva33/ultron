package main

import (
	"crypto/sha256"
	"errors"
	"fmt"

	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// The repository is public: no tracked file says who wrote it or where it
// runs. A failure names the file, the line and the kind, never what it found.
//
// The words no rule can know (names, companies, projects) are one per line
// in a file outside the repository: ULTRON_PRIVATE_MARKERS, else
// private-markers in the Ultron home. A line that starts with # is a comment.

const (
	kindHome    = "a home folder"
	kindMail    = "an e-mail address"
	kindNetwork = "a private address"
	kindSecret  = "what reads like a secret"
	kindWord    = "a private word"
)

// What an example or a fixture may hold. Each list is closed: add to it only
// what belongs to nobody.
var (
	homeUsers = []string{"alice", "dev", "u", "x", "..."}

	// Domains nobody can own: RFC 2606, RFC 6761 and ICANN's .internal.
	sampleDomain = regexp.MustCompile(`(?i)(?:^|\.)(?:example\.(?:com|org|net)|example|invalid|test|internal)$`)
	sampleMails  = []string{
		"noreply@anthropic.com",                  // the co-author address of Claude's own commits
		"git@github.com",                         // the user of every ssh address there
		"alice@github.com", "planted@github.com", // the user part of a URL that is refused
		"bot@mac.tail1.ts.net", // a tailnet address that is refused
	}
	sampleHosts = []string{"mac.tail1.ts.net", "mac.tail.ts.net"} // a tailnet of nobody's

	sampleAddresses = []string{
		"10.0.0.1", "10.0.0.2", "10.0.0.5", "10.1.2.3", "10.4.5.6", "172.16.0.1", "172.31.255.255", // a private host that is refused
		"192.168.0.1", "192.168.1.1", "192.168.1.2", "192.168.1.10",
		"10.0.0.0", "172.16.0.0", "192.168.0.0", "100.64.0.0", "169.254.0.0", // the names of whole ranges
		"100.64.0.1", "169.254.1.1", // the first of a range
		"169.254.169.254", "100.100.100.200", // the metadata service of the clouds
		"10.221.0.0", "10.221.0.5", "10.221.0.16", "10.221.0.99", // the compose file's own network
		"100.101.2.3", "fd7a:115c:a1e0::1", "fd00::1", "fe80::1", // made up, in Tailscale's ranges and the first of a local one
		"fd00:1::", "fd00:ec2::254", // the metadata service of a cloud
	}
)

var (
	homePath = regexp.MustCompile(`(?i)[/\\](?:Users|home)[/\\]+([\w.-]+)`)
	// As Claude names a project's folder. A dash ends the name there.
	homeSlug = regexp.MustCompile(`-Users-([A-Za-z0-9._]+)|(?:^|[^\w-])-home-([A-Za-z0-9._]+)`)
	mail     = regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,})`)
	ipv4     = regexp.MustCompile(`\d{1,3}(?:\.\d{1,3}){3}`)
	ipv6     = regexp.MustCompile(`(?i)\b(?:f[cd][0-9a-f]{2}|fe[89ab][0-9a-f]):[0-9a-f:]*`)
	tailnet  = regexp.MustCompile(`(?i)[a-z0-9-]+(?:\.[a-z0-9-]+)*\.ts\.net\b`)
	ownHost  = regexp.MustCompile(`(?:^|[^\w.-])[A-Za-z0-9-]+\.local(?:$|[^\w.-]|\.(?:$|\W))`)
	carrier  = netip.MustParsePrefix("100.64.0.0/10") // Tailscale's too
	unescape = strings.NewReplacer(`\/`, "/", "%2F", "/", "%2f", "/", "%40", "@", `\u0040`, "@", "&#64;", "@", "&#x40;", "@")

	codeFile = regexp.MustCompile(`\.(?:go|tsx?|m?js|sql|sh|css)$`)
	// "token := t.token", "PASSWORD="+p: a name stands there and no value.
	named = regexp.MustCompile(`(?i)([a-z_-]*(?:token|secret|pass|pwd|key|auth|cred)[a-z_]*["']?\s*)(?::=|[=!]=|[=:])\s*(?:"\s*\+\s*|[&*(]+)?(?:[a-z_]+(?:$|[^\w-])|%\+?[a-z]\b|"[^\s"]{0,3}"|<|$)`)

	// Values that open nothing, each a whole word.
	sampleSecret = regexp.MustCompile(`\bult_(?:edge|agent|operator)_(?:test|nope|forged|never_read)\b|` +
		`\b(?:(?:0123456789abcdef){2}(?:01234567)?|(?:fedcba9876543210){2}|00112233445566778899aabbccddeeff|0{31}1|` +
		`4b825dc642cb6eb9a060e54bf8d69288fbee4904)\b`) // the last is git's empty tree

	// Checksums in the form their tool writes them.
	checksum = regexp.MustCompile(`\bsha256:[0-9a-f]{64}\b|\bh1:[A-Za-z0-9+/]{43}=|\bsha512-[A-Za-z0-9+/]{86}==`)
	// A session's transcript, named by its id.
	transcript = regexp.MustCompile(`/[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\b`)
)

// scannerCases is the one file whose lines are secrets to the scanner by the
// dozen: its own cases.
const scannerCases = "internal/infra/scanner/scanner_test.go"

func homes(line string) bool {
	return slices.ContainsFunc(append(homePath.FindAllStringSubmatch(line, -1), homeSlug.FindAllStringSubmatch(line, -1)...), func(m []string) bool {
		return !slices.Contains(homeUsers, strings.ToLower(strings.Join(m[1:], "")))
	})
}

func mails(line string) bool {
	return slices.ContainsFunc(mail.FindAllStringSubmatch(line, -1), func(m []string) bool {
		return !sampleDomain.MatchString(m[1]) && !slices.Contains(sampleMails, strings.ToLower(m[0]))
	})
}

func network(line string) bool {
	for _, s := range append(ipv4.FindAllString(line, -1), ipv6.FindAllString(line, -1)...) {
		a, err := netip.ParseAddr(strings.TrimRight(s, ":"))
		if err != nil {
			if a, err = netip.ParseAddr(s); err != nil {
				continue
			}
		}
		if (a.IsPrivate() || a.IsLinkLocalUnicast() || carrier.Contains(a)) && !slices.Contains(sampleAddresses, a.String()) {
			return true
		}
	}
	return ownHost.MatchString(line) || slices.ContainsFunc(tailnet.FindAllString(line, -1), func(s string) bool {
		return !slices.Contains(sampleHosts, strings.ToLower(s))
	})
}

// secrets are the rules of the scanner that flag a line. In code a name where
// a value would stand is no secret.
func secrets(name, line string) []string {
	for _, re := range []*regexp.Regexp{checksum, sampleSecret} {
		line = re.ReplaceAllString(line, "")
	}
	line = transcript.ReplaceAllString(line, "/")
	line = strings.ReplaceAll(line, ":=", "=") // the scanner knows ":" and "="
	all := scanner.DocRules(line)
	if slices.Contains(all, "assignment") && codeFile.MatchString(name) && !slices.Contains(scanner.DocRules(named.ReplaceAllString(line, "${1}_ ")), "assignment") {
		all = slices.DeleteFunc(all, func(rule string) bool { return rule == "assignment" })
	}
	return all
}

// fold makes José and JOSE one word.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFD.String(s))
}

// found is one hit: line 0 is the file's name. row is how a line that was
// read and holds no secret stands in testdata/public-lines.txt.
type found struct {
	line      int
	kind, row string
}

// publicAddress is where the project is published. The account in it is a
// private word anywhere else.
const publicAddress = "github.com/DanielSilva33/ultron"

// publicPlace is that address, also at the end of a sentence, and not a longer
// name that begins with it.
var publicPlace = regexp.MustCompile(regexp.QuoteMeta(fold(publicAddress)) + `(?:\.git)?(\.?(?:[^\w.-]|$))`)

// judge is all of a file that the public may not see. words are folded.
func judge(name, text string, words []string) (all []found) {
	for i, line := range strings.Split(name+"\n"+text, "\n") {
		line = unescape.Replace(line)
		for kind, bad := range map[string]bool{kindHome: homes(line), kindMail: mails(line), kindNetwork: network(line)} {
			if bad {
				all = append(all, found{line: i, kind: kind})
			}
		}
		if name != scannerCases {
			sum := sha256.Sum256([]byte(strings.Join(strings.Fields(line), " "))) // gofmt may align it anew
			for _, rule := range secrets(name, line) {
				all = append(all, found{i, kindSecret + " (" + rule + ")", fmt.Sprintf("%s %s %x", name, rule, sum[:6])})
			}
		}
		if name == "LICENSE" && strings.HasPrefix(line, "Copyright (c) ") {
			continue // the one place that names him
		}
		line = publicPlace.ReplaceAllString(fold(line), "$1")
		for n, w := range words {
			if strings.Contains(line, w) {
				all = append(all, found{line: i, kind: fmt.Sprintf("%s (number %d of the list)", kindWord, n+1)})
			}
		}
	}
	return all
}

// privateWords is the list outside the repository, nil when there is none.
// An error does not repeat the path: it lies in somebody's home.
func privateWords(path string) (words []string, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) || path == "" {
		return nil, nil
	} else if err != nil {
		return nil, errors.New("the list of private words is there and does not read")
	}
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			words = append(words, fold(l))
		}
	}
	return words, nil
}

// wordsPath is read by TestMain, before it moves ULTRON_HOME.
func wordsPath() string {
	if p := os.Getenv("ULTRON_PRIVATE_MARKERS"); p != "" {
		return p
	}
	home, err := config.Home()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "private-markers")
}

// Said by the guard and read by scripts/check.sh.
const (
	wordsChecked = "private words: checked"
	wordsMissing = "private words: NOT CHECKED, there is no list (ULTRON_PRIVATE_MARKERS, else private-markers in the Ultron home)"
)

func TestTrackedFilesArePublic(t *testing.T) {
	words, err := privateWords(privateWordsPath)
	switch {
	case err != nil:
		t.Error(err)
	case len(words) > 0:
		t.Logf("%s, %d of them", wordsChecked, len(words))
	default:
		t.Log(wordsMissing)
	}
	b, err := os.ReadFile(filepath.Join("testdata", "public-lines.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]bool{} // whether a line still needs it
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" && !strings.HasPrefix(l, "#") {
			rows[l] = false
		}
	}
	for i, f := range trackedFiles(t) {
		hits := judge(f.name, f.text, words)
		name := f.name
		if len(hits) > 0 && slices.ContainsFunc(hits, func(h found) bool { return h.line == 0 }) {
			name = fmt.Sprintf("file %d of git ls-files", i+1)
		}
		for _, h := range hits {
			if _, read := rows[h.row]; read {
				rows[h.row] = true
				continue
			}
			at := fmt.Sprintf("%s:%d", name, h.line)
			if h.line == 0 {
				at = name + ": its name"
			}
			t.Errorf("%s holds %s", at, h.kind)
			if h.row != "" && name == f.name {
				t.Logf("  if it opens nothing: %s", h.row)
			}
		}
	}
	for row, used := range rows {
		if !used {
			t.Errorf("testdata/public-lines.txt: no line needs this row: %s", row)
		}
	}
}

// tracked is a file git lists, as it is in the work tree. A link's text is
// where it points.
type tracked struct{ name, text string }

func trackedFiles(t *testing.T) (all []tracked) {
	t.Helper()
	top := filepath.Join("..", "..")
	out, err := exec.Command("git", "-C", top, "ls-files", "-z").Output()
	if err != nil {
		t.Skipf("not a git checkout: %v", err)
	}
	names := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	if len(names) < 100 {
		t.Fatalf("git lists %d files", len(names))
	}
	for i, name := range names {
		path := filepath.Join(top, name)
		st, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted and not committed yet
		}
		var b []byte
		if err == nil && st.Mode()&fs.ModeSymlink != 0 {
			var to string
			to, err = os.Readlink(path)
			b = []byte(to)
		} else if err == nil {
			b, err = os.ReadFile(path)
		}
		if err != nil { // its message would repeat the name
			t.Fatalf("file %d of git ls-files does not read", i+1)
		}
		all = append(all, tracked{name, string(b)})
	}
	return all
}

// The guard sees each kind, in a text and in a name, and lets the samples by.
func TestGuardOfPublicFiles(t *testing.T) {
	user, words := "some"+"body", []string{fold("Zé Ninguém"), "acmecorp"}
	key := "sk-" + "live-Zq8XvR2mN4pL7tK9wY3bC6dF"
	for text, want := range map[string]string{
		"see /Users/" + user + "/code":                kindHome,
		`"cwd":"\/Users\/` + user + `"`:               kindHome,
		"projects/-Users-" + user + "-code":           kindHome,
		"/home/" + user:                               kindHome,
		"/Users/" + "dev-" + user + "/code":           kindHome,
		"/home/" + "x-" + user:                        kindHome,
		"projects/-home-" + user + "-code":            kindHome,
		"file%3A%2F%2FUsers%2F" + user:                kindHome,
		`C:\Users\` + user:                            kindHome,
		`"C:\\Users\\` + user + `\\code"`:             kindHome,
		user + `\u0040gmail` + ".com":                 kindMail,
		user + "&#64;gmail" + ".com":                  kindMail,
		user + "&#x40;gmail" + ".com":                 kindMail,
		"mail " + user + "@gmail" + ".com":            kindMail,
		user + "@notexample" + ".com":                 kindMail,
		user + "@example.com" + ".br":                 kindMail,
		user + "%40gmail" + ".com":                    kindMail,
		user + "@users.noreply.github" + ".com":       kindMail,
		"host 192.168." + "7.7:80":                    kindNetwork,
		"10." + "9.8.7.":                              kindNetwork,
		"172." + "20.1.4":                             kindNetwork,
		"100." + "90.80.70":                           kindNetwork,
		"[fd7a:115c:a1e0" + "::beef]:80":              kindNetwork,
		"fe80" + "::1c2:3ff:fe4:5":                    kindNetwork,
		"http://box.tail9" + ".ts.net/":               kindNetwork,
		"ssh Some-MacBook" + ".local":                 kindNetwork,
		"use " + key:                                  kindSecret + " (sk-key)",
		"tok" + "en := \"" + "hunter2-hunter2" + "\"": kindSecret + " (assignment)",
		"DB_PASS" + "WORD=hunter2hunter":              kindSecret + " (assignment)",
		"by ZE NINGUEM himself":                       kindWord + " (number 1 of the list)",
		"github.com/AcmeCorp-hq/x":                    kindWord + " (number 2 of the list)",
	} {
		for line, got := range map[int][]found{2: judge("a.go", "one\n"+text, words), 0: judge(text, "", words)} {
			if line == 0 && want == kindSecret+" (assignment)" {
				continue // no name of a file reads so
			}
			if !slices.ContainsFunc(got, func(f found) bool { return f.line == line && f.kind == want }) {
				t.Errorf("line %d, %q: %+v, want %s", line, text, got, want)
			}
		}
	}
	for _, text := range []string{
		"/Users/alice/code", "-Users-alice-code", "/home/dev", "/home/", `C:\Users\alice\code`, `bob\u0040example.com`, "-home-alice-code", "a-home-page", "/home-page", "bob@example.com", "bob@mail.example.org", "bob@evil.example", "git@github.com:alice/x",
		"127.0.0.1", "192.0.2.7", "198.51.100.1", "203.0.113.9", "2001:db8::1", "10.0.0.5", "version 1.10.0", "x := o.Local(ctx)", ".env.local", "settings.local.json",
		"token := cfg.Token", "PASS" + "WORD=\"+p.Password)", "Bearer ult_agent_test", "sha256:" + strings.Repeat("9f3a7c1e", 8), "acme corp",
	} {
		if got := judge("a.go", text, words); len(got) > 0 {
			t.Errorf("%q: %+v", text, got)
		}
	}
	for name, want := range map[string]bool{"internal/infra/scanner/scanner.go": true, "internal/infra/scanner/talk.go": true, scannerCases: false} {
		if got := judge(name, "use "+key, nil); (len(got) > 0) != want {
			t.Errorf("a key in %s: %+v, want a hit: %t", name, got, want)
		}
	}
	mine := "Copyright (c) 2026 AcmeCorp"
	if len(judge("LICENSE", mine, words)) != 0 || len(judge("LICENSE", "x\nAcmeCorp", words)) != 1 || len(judge("README.md", mine, words)) != 1 {
		t.Error("the copyright line of LICENSE, and nothing else, may hold a private word")
	}
	account := strings.Split(publicAddress, "/")[1]
	for text, want := range map[string]int{
		"git clone https://" + publicAddress + ".git": 0,
		"It lives at " + publicAddress + ".":          0,
		"(see " + publicAddress + ".git.) It":         0,
		publicAddress + ".io":                         1,
		publicAddress + ". By " + account:             1,
		publicAddress + "/cmd by " + account:          1,
		"github.com/" + account + "/other":            1,
		publicAddress + "-private":                    1,
		publicAddress + ".git-private":                1,
		publicAddress + "/" + account:                 1,
	} {
		if got := judge("a.go", text, []string{fold(account)}); len(got) != want {
			t.Errorf("%q: %+v, want %d", text, got, want)
		}
	}
}

func TestPrivateWords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "words")
	if words, err := privateWords(path); words != nil || err != nil {
		t.Errorf("no list: %q, %v", words, err)
	}
	for text, want := range map[string]string{"": "", "# a comment\n\n": "", "# names\n Zé \r\nAcme Corp\n": "ze|acme corp"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if words, err := privateWords(path); strings.Join(words, "|") != want || err != nil {
			t.Errorf("%q: %q, %v", text, words, err)
		}
	}
	if _, err := privateWords(filepath.Dir(path)); err == nil {
		t.Error("a list that does not read passes for none")
	}
	t.Setenv("ULTRON_PRIVATE_MARKERS", "")
	t.Setenv("ULTRON_HOME", "/h")
	if p := wordsPath(); p != "/h/private-markers" {
		t.Errorf("the default list is %s", p)
	}
	t.Setenv("ULTRON_PRIVATE_MARKERS", "/w")
	if p := wordsPath(); p != "/w" {
		t.Errorf("the named list is %s", p)
	}
}

// check.sh says at its end that the words were not checked, and fails for it
// with --release. Only the guard's own line counts as checked.
func TestGateSaysThatNoWordWasChecked(t *testing.T) {
	log := filepath.Join(t.TempDir(), "test.log")
	for _, c := range []struct{ said, release, want string }{
		{wordsChecked + ", 3 of them", "1", "0 []"},
		{wordsMissing, "0", "0 [ (private words NOT CHECKED: no list)]"},
		{wordsMissing, "1", "1 [ (private words NOT CHECKED: no list)]"},
		{"ok", "1", "1 [ (private words NOT CHECKED: no list)]"},
	} {
		if err := os.WriteFile(log, []byte("=== RUN\n    public_test.go:1: "+c.said+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-uc", `eval "$(sed -n '/^private_words() {/,/^}/p' ../../scripts/check.sh)"
release=$2; private_words "$1" >/dev/null; echo "$? [${words_note:-}]"`, "bash", log, c.release)
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != c.want {
			t.Errorf("%q, release %s: %s (%v), want %s", c.said, c.release, out, err, c.want)
		}
	}
}

// The guard's red test prints the row that turns it green, so the gate's last
// line says how many there are: one more is seen.
func TestGateCountsTheRowsOfTheGuard(t *testing.T) {
	list := filepath.Join(t.TempDir(), "rows")
	if err := os.WriteFile(list, []byte("# why\n\na.go sk-key 1\nb.go hex 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-uc", `eval "$(sed -n '/^rows_note() {/,/^}/p' ../../scripts/check.sh)"; rows_note "$1"`, "bash", list)
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != " (2 lines passed by public-lines.txt)" {
		t.Errorf("%q, %v", out, err)
	}
	b, err := os.ReadFile("../../scripts/check.sh")
	if err != nil {
		t.Fatal(err)
	}
	const call = "$(rows_note cmd/ultron/testdata/public-lines.txt)\"\n"
	if n := strings.Count(string(b), call); n != 2 || !strings.HasSuffix(string(b), call) {
		t.Errorf("check.sh's last line, green or red, says it %d times, want 2", n)
	}
}
