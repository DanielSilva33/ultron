package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// loginShape is what `claude setup-token` prints: no API key, which bills
// apart from the plan, and no other service's token.
var loginShape = regexp.MustCompile(`^sk-ant-oat[0-9]{2}-[A-Za-z0-9._~+/=-]{20,1000}$`)

// laneLogin stores the token `claude setup-token` made. A terminal would
// echo what is pasted, so it takes a pipe or a file only, and no message
// repeats any of what it read.
func laneLogin(home string, args []string, in *os.File, out io.Writer) error {
	if len(args) > 0 {
		return errors.New("lane login: takes no argument: the token comes on stdin")
	}
	if fi, err := in.Stat(); err != nil || fi.Mode()&os.ModeCharDevice != 0 {
		return errors.New("lane login: stdin is a terminal, which would show the token: pbpaste | ultron lane login")
	}
	b, err := io.ReadAll(io.LimitReader(in, 8<<10))
	if err != nil {
		return errors.New("lane login: stdin could not be read")
	}
	tok := strings.TrimSpace(string(b))
	if !loginShape.MatchString(tok) {
		return errors.New("lane login: stdin does not hold one token of `claude setup-token`; nothing was stored")
	}
	path := config.LaneLoginPath(home)
	if err := config.WriteSecret(path, []byte(tok+"\n")); err != nil {
		return fmt.Errorf("lane login: %w", err)
	}
	_, err = fmt.Fprintln(out, "lane login: stored at", path)
	return err
}
