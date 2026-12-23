package main

import (
	"net/url"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func TestReadOnlyURL(t *testing.T) {
	t.Setenv("ULTRON_RO_DATABASE_URL", "")
	base := config.Brain{DatabasePasswordFile: "/run/app", ROPasswordFile: "/run/ro"}
	for name, c := range map[string]struct {
		url, user, role, pw string
	}{
		"login swap": {"postgres://ultron_app@db:5432/ultron?sslmode=disable", "ultron_ro", "", "/run/ro"},
	} {
		cfg := base
		cfg.DatabaseURL = c.url
		got, pw, err := readOnlyURL(cfg)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(got)
		q := u.Query()
		if u.User.Username() != c.user || q.Get("role") != c.role || pw != c.pw || q.Get("default_transaction_read_only") != "on" {
			t.Errorf("%s: %s pw=%s", name, got, pw)
		}
	}
	// A role swap would log the read pool in as the writer's login, which can
	// SET ROLE back: refuse it unless ULTRON_RO_DATABASE_URL names a login.
	swap := config.Brain{DatabaseURL: "postgres://ultron@127.0.0.1:5440/ultron?role=ultron_app", DatabasePasswordFile: "/run/app", ROPasswordFile: "/run/ro"}
	if got, _, err := readOnlyURL(swap); err == nil {
		t.Errorf("role-swap URL accepted for the read pool: %s", got)
	}
	t.Setenv("ULTRON_RO_DATABASE_URL", "postgres://ultron_ro@other:5432/ultron")
	got, pw, _ := readOnlyURL(config.Brain{DatabaseURL: "postgres://ultron_app@db/ultron", ROPasswordFile: "/run/ro"})
	if u, _ := url.Parse(got); u.Host != "other:5432" || pw != "/run/ro" {
		t.Errorf("override: %s %s", got, pw)
	}
}
