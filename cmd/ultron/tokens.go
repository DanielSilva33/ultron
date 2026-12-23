package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

// agentTokenFile is the default of every agent-runnable verb: the agent
// class reads but cannot curate.
func agentTokenFile(home string) string { return config.TokenPath(home, domain.ClassAgent) }

// operatorTokenFile is the default --token-file of an operator verb. It is
// the only place cmd/ultron names the operator class (operator_ref_test.go).
func operatorTokenFile(home string) string { return config.TokenPath(home, domain.ClassOperator) }

// operatorFlag is the opt-in of a verb an agent may also run (memory
// propose and flag): set, the verb goes through operatorToken.
func operatorFlag(fl *flag.FlagSet) *bool {
	return fl.Bool("operator", false, "use the operator token")
}

// operatorToken gates an operator verb on the operator token. The error
// names the class and the file, never the content.
func operatorToken(home, verb string) (string, error) {
	return operatorTokenFrom(home, operatorTokenFile(home), verb)
}

// operatorTokenFrom checks path's token against the brain's hashes: project
// tier and card prune act locally, so no brain call would refuse an agent token.
func operatorTokenFrom(home, path, verb string) (string, error) {
	tok, err := config.ReadSecret(path)
	if err == nil && tok == "" {
		err = errors.New(path + ": empty")
	}
	if err == nil {
		err = isOperator(home, path, tok)
	}
	if err != nil {
		return "", fmt.Errorf("%s needs the operator token: %w", verb, err)
	}
	return tok, nil
}

func isOperator(home, path, tok string) error {
	hp := config.TokenHashesPath(home)
	if err := pinnedToHome("ULTRON_TOKEN_HASHES_FILE", hp); err != nil {
		return err
	}
	hashes, err := config.ReadTokenHashes(hp)
	if err != nil {
		return err
	}
	a, err := auth.NewAuthenticator(hashes)
	if err != nil {
		return fmt.Errorf("%s: %w", hp, err)
	}
	if c, err := a.Authenticate(tok); err != nil || c != domain.ClassOperator {
		return errors.New(path + ": not the operator token in " + hp)
	}
	return nil
}

// pinnedToHome refuses env when it names a file other than the home's: a
// forged ULTRON_HOME passes the gate with its own tokens, and the CLI reads
// and writes only the home's files, so a divergent override fails loudly.
func pinnedToHome(env, homePath string) error {
	if v := os.Getenv(env); v != "" && filepath.Clean(v) != homePath {
		return fmt.Errorf("%s=%s differs from %s: the CLI uses only the home's file; unset it", env, v, homePath)
	}
	return nil
}
