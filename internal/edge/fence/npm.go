package fence

import (
	"regexp"
	"strings"
)

var (
	npmCode = regexp.MustCompile(`(?m)^npm error code (\S+)$`)
	// notTheFiles are npm's codes for this Mac and for the way to the
	// registry: trying again can help, and no writer can. A 403 is what the
	// fence's proxy says of a registry it may not dial, and nothing but the
	// registry is asked (--allow-remote=none).
	notTheFiles = regexp.MustCompile(`^(ENOTFOUND|EAI_\w+|ECONN(REFUSED|RESET|ABORTED|ECTIONTIMEOUT)|E?(SOCKET)?TIMEDOUT|E(IDLE|RESPONSE|TRANSFER)TIMEOUT|EHOST(UNREACH|DOWN)|ENET(UNREACH|DOWN|RESET)|EADDRNOTAVAIL|EPIPE|EPROTO|EINVALIDPROXY|EAUTHIP` +
		`|ERR_(SOCKET|STREAM|SSL|TLS|HTTP2?)_\w+|(UNABLE_TO|CERT|SELF_SIGNED|DEPTH_ZERO)_\w+|E(401|403|407|408|429|5\d\d)|FETCH_\w+|(Z|TAR)_\w+|EBADSIZE|E(INVALID|MAX)REDIRECT` +
		`|EACCES|EPERM|ENOSPC|EDQUOT|EROFS|EIO|E[MN]FILE|ENOMEM|EBUSY|EAGAIN)$`)
	registrySaid = regexp.MustCompile(`^(E404|EINTEGRITY)$`)
	aside        = regexp.MustCompile(`^(code|syscall|errno|path|dest|A complete log of this run) `)
)

// NPMRefused is what npm said of the project's files when it ran and would
// not install them, in one line. It is "" when what stopped npm is this Mac
// or the network, and when nothing in said is npm's. A code nobody knows is
// the files': the head's writer can look into it, a wait cannot.
func NPMRefused(said string) string {
	code := ""
	if m := npmCode.FindStringSubmatch(said); m != nil {
		code = m[1]
	}
	if notTheFiles.MatchString(code) || strings.Contains(said, "npm error Exit handler never called!") { // npm died of something else
		return ""
	}
	why := "npm error"
	if code != "" {
		why += " code " + code
	}
	found := code != ""
	for l := range strings.Lines(said) {
		l, ours := strings.CutPrefix(strings.TrimSpace(l), "npm error")
		if l = strings.TrimSpace(l); !ours || l == "" || aside.MatchString(l) {
			continue
		}
		if found = true; strings.HasPrefix(l, "Clean install a project") { // the pages of help
			break
		}
		why += " " + l
	}
	if !found {
		return ""
	}
	if r := []rune(why); len(r) > 240 {
		why = string(r[:240])
	}
	return why
}

// RegistrySaid says whether npm stopped on the registry's word about a
// package: not there, or other bytes than the lock file names. It is a fault
// of the files, and now and then the registry's own.
func RegistrySaid(said string) bool {
	m := npmCode.FindStringSubmatch(said)
	return m != nil && registrySaid.MatchString(m[1])
}
