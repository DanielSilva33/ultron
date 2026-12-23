package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

// token init creates any missing token and Postgres password (superuser,
// ultron_app, ultron_ro); token rotate <class> replaces one token. Both
// rewrite the hash file the brain reads. Tokens are never printed: read them from their 0600 file.
func token(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ultron token init | rotate <edge|agent|operator>")
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	// The brain loads ULTRON_TOKEN_HASHES_FILE: writing the home's copy instead would not reach it.
	if err := pinnedToHome("ULTRON_TOKEN_HASHES_FILE", config.TokenHashesPath(home)); err != nil {
		return err
	}
	var old error
	switch args[0] {
	case "init":
		if old, err = oldVolume(home); err != nil {
			return err
		}
		for _, c := range domain.Classes {
			if !config.Exists(config.TokenPath(home, c)) {
				if err := writeToken(home, c); err != nil {
					return err
				}
			}
		}
		for _, p := range []string{config.PGPasswordPath(home), config.AppPasswordPath(home), config.ROPasswordPath(home)} {
			if config.Exists(p) || old != nil && p == config.PGPasswordPath(home) {
				continue
			}
			b := make([]byte, 24)
			if _, err := rand.Read(b); err != nil {
				return err
			}
			if err := config.WriteSecret(p, []byte(base64.RawURLEncoding.EncodeToString(b)+"\n")); err != nil {
				return err
			}
		}
	case "rotate":
		if len(args) != 2 || !domain.Class(args[1]).Valid() {
			return errors.New("usage: ultron token rotate <edge|agent|operator>")
		}
		if err := writeToken(home, domain.Class(args[1])); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown token command %q", args[0])
	}
	hashes := map[domain.Class]string{}
	for _, c := range domain.Classes {
		t, err := config.ReadSecret(config.TokenPath(home, c))
		if err != nil {
			return err
		}
		hashes[c] = auth.Hash(t)
	}
	if err := config.WriteTokenHashes(config.TokenHashesPath(home), hashes); err != nil {
		return err
	}
	fmt.Printf("tokens: %s/tokens/{edge,agent,operator} (0600)\nhashes: %s\n", home, config.TokenHashesPath(home))
	if args[0] == "rotate" {
		fmt.Println("restart the brain to load the new hash: docker compose -f deploy/compose.yaml restart brain")
	}
	return old
}

// oldVolume is why this home gets no new superuser password. A brain on
// another machine has no volume here.
func oldVolume(home string) (old, err error) {
	place, err := config.LoadPlace(home)
	if err != nil {
		return nil, err
	}
	if strings.TrimRight(brainURLOf(home, os.Getenv), "/") != place.URL() {
		return nil, nil
	}
	return install.Brain{Place: place, Home: home, Docker: docker, Command: invoked()}.OldVolume(context.Background()), nil
}

func writeToken(home string, c domain.Class) error {
	t, err := auth.Generate(c)
	if err != nil {
		return err
	}
	return config.WriteSecret(config.TokenPath(home, c), []byte(t+"\n"))
}
