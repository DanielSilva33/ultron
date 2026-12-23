package fence

import (
	"strings"
	"testing"
)

// TestNPMRefused: what npm says of the files is a verdict on them, a code
// nobody knows too. What it says of the Mac or the network is none.
func TestNPMRefused(t *testing.T) {
	usage := "npm error\nnpm error Clean install a project\nnpm error\nnpm error Usage:\n" + strings.Repeat("npm error   --omit Dependency types to omit\n", 60)
	for _, c := range []struct{ name, said, want string }{
		{"out of step", "npm warn x\nnpm error code EUSAGE\nnpm error\nnpm error `npm ci` can only install when they are in sync.\nnpm error\nnpm error Missing: a@1.0.0 from lock file\n" + usage,
			"npm error code EUSAGE `npm ci` can only install when they are in sync. Missing: a@1.0.0 from lock file"},
		{"an address", "npm error code EALLOWREMOTE\nnpm error Fetching packages of type \"remote\" have been disabled\nnpm error A complete log of this run can be found in: /tmp/x\n",
			"npm error code EALLOWREMOTE Fetching packages of type \"remote\" have been disabled"},
		{"a code nobody knows", "npm error code ENEWONE\nnpm error it is new\n", "npm error code ENEWONE it is new"},
		{"a number", "npm error code 1\nnpm error git dep preparation failed\n", "npm error code 1 git dep preparation failed"},
		{"no code", "npm error Invalid version. Must be a string.\n", "npm error Invalid version. Must be a string."},
		{"no such version", "npm error code E404\nnpm error 404 Not Found - GET https://registry.npmjs.org/a\n", "npm error code E404 404 Not Found - GET https://registry.npmjs.org/a"},
		{"npm that died", "npm error Exit handler never called!\nnpm error This is an error with npm itself.\n", ""},
		{"no npm", "/bin/sh: npm: command not found\n", ""},
		{"an npm that is too old", "this npm has no --allow-remote: name a newer one\n", ""},
		{"killed at once", "", ""},
		{"a word of it in a warning", "npm warn npm error code EUSAGE\n", ""},
	} {
		if got := NPMRefused(c.said); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	for _, code := range strings.Fields(`ENOTFOUND EAI_AGAIN EAI_FAIL ECONNREFUSED ECONNRESET ECONNABORTED ECONNECTIONTIMEOUT ETIMEDOUT ESOCKETTIMEDOUT EIDLETIMEOUT ERESPONSETIMEOUT ETRANSFERTIMEOUT
		EHOSTUNREACH ENETUNREACH ENETDOWN EPIPE EPROTO ERR_SOCKET_TIMEOUT ERR_STREAM_PREMATURE_CLOSE ERR_SSL_WRONG_VERSION_NUMBER ERR_TLS_CERT_ALTNAME_INVALID
		UNABLE_TO_GET_ISSUER_CERT_LOCALLY CERT_HAS_EXPIRED SELF_SIGNED_CERT_IN_CHAIN DEPTH_ZERO_SELF_SIGNED_CERT E403 E407 E408 FETCH_ERROR FETCH_ABORTED EBADSIZE EMAXREDIRECT E429 E500 E502 E503 EACCES EPERM ENOSPC EROFS EMFILE ENFILE EIO ENOMEM
		E401 Z_BUF_ERROR Z_DATA_ERROR TAR_BAD_ARCHIVE TAR_ENTRY_ERROR`) {
		if got := NPMRefused("npm error code " + code + "\nnpm error it could be E404\n"); got != "" {
			t.Errorf("%s is a verdict on the files: %q", code, got)
		}
	}
	if got := NPMRefused("npm error code EUSAGE\nnpm error " + strings.Repeat("\u20ac", 400) + "\n"); len([]rune(got)) != 240 {
		t.Errorf("%d characters, want 240", len([]rune(got)))
	}
}

// TestRegistryAnswers: what the registry says of a package may be its own
// fault, and only main's lock file, which installed before, can tell.
func TestRegistryAnswers(t *testing.T) {
	for code, want := range map[string]bool{"E404": true, "EINTEGRITY": true, "EUSAGE": false, "ETARGET": false, "E4040": false} {
		if got := RegistrySaid("npm warn x\nnpm error code " + code + "\nnpm error it\n"); got != want {
			t.Errorf("%s: %v, want %v", code, got, want)
		}
	}
	if RegistrySaid("npm warn npm error code E404\n") || RegistrySaid("") {
		t.Error("a word of it in a warning")
	}
}
