package pgtest

import (
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
)

// Refusing is the URL of a server that answers every login with the SQLSTATE
// that code gives then, and closes the connection with no answer for "".
func Refusing(t testing.TB, code func() string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			b := pgproto3.NewBackend(c, c)
			if _, err := b.ReceiveStartupMessage(); err == nil {
				if no := code(); no != "" {
					b.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: no, Message: "refused"})
					_ = b.Flush()
				}
			}
			c.Close()
		}
	}()
	return "postgres://ultron@" + ln.Addr().String() + "/ultron?sslmode=disable"
}
