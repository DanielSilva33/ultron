package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
	"github.com/DanielSilva33/ultron/internal/service/session"
)

const sessionUsage = "usage: ultron session brief [--project P] [--section policy|directives|meter|flight|running|waiting|next|answers] [--brain URL] [--token-file F]"

var briefSections = []string{session.SecPolicy, session.SecDirectives, session.SecMeter, session.SecFlight,
	session.SecRunning, session.SecWaiting, session.SecNext, session.SecAnswers}

func sessionMain(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	return sessionCmd(home, cwd, args, os.Stdout)
}

// sessionCmd prints a preview of the brief the hook gives the project's
// orchestrator session. It takes no role: only the hook does.
func sessionCmd(home, cwd string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "brief" {
		return errors.New(sessionUsage)
	}
	fl := flag.NewFlagSet("session brief", flag.ContinueOnError)
	brain := brainFlag(fl)
	tokenFile := fl.String("token-file", agentTokenFile(home), "read-capable token file (default: the agent token)")
	name := fl.String("project", "", "orchestrator project (default: the cwd's)")
	section := fl.String("section", "", "print one section without its line cap")
	if err := fl.Parse(args[1:]); err != nil {
		return err
	}
	if fl.NArg() > 0 || *section != "" && !slices.Contains(briefSections, *section) {
		return errors.New(sessionUsage)
	}
	hc, err := config.LoadHook(home)
	if err != nil {
		return err
	}
	roots := edge.ExpandRoots(hc.Roots)
	proj := edge.ResolveProject(cwd, roots, hc.Policy)
	if *name != "" {
		var ok bool
		if proj, ok = edge.FindProject(*name, roots, hc.Policy); !ok {
			return fmt.Errorf("project %q: no such folder under the config's roots", *name)
		}
	}
	p, ok := orchestratorProject(hc, proj)
	if !ok {
		return fmt.Errorf("project %q is not registered under orchestrator in %s", proj.Slug, config.ConfigPath(home))
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return err
	}
	tok, err := config.ReadSecret(*tokenFile)
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	svc := session.Service{Brain: briefBrain{&brainclient.Client{BaseURL: *brain, Token: tok}}, Store: sessionfile.Store{Home: home}, Now: time.Now}
	text, err := svc.Brief(context.Background(), p, *section)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, text)
	return err
}

func orchestratorProject(hc config.Hook, proj edge.Project) (session.Project, bool) {
	_, reg, ok := hc.Orchestrator(proj.Slug)
	if !ok || proj.Dir == "" || proj.Slug == domain.OtherProject {
		return session.Project{}, false
	}
	return session.Project{Slug: proj.Slug, Dir: proj.Dir, StateFile: reg.StateFile, Production: reg.ProductionRepos}, true
}

// briefBrain is the brain as the brief reads it.
type briefBrain struct{ c *brainclient.Client }

func (b briefBrain) LiveRuns(ctx context.Context, project, sessionID string) ([]api.AgentRun, error) {
	return b.c.ListRuns(ctx, brainclient.RunsQuery{Project: project, Session: sessionID, Live: true, Limit: 200})
}

func (b briefBrain) Run(ctx context.Context, id string) (api.RunDetail, error) {
	return b.c.GetRun(ctx, id)
}

func (b briefBrain) Limits(ctx context.Context) (api.Limits, error) { return b.c.Limits(ctx) }

// Answers of a brain from before the route are none: the brief must not fail.
func (b briefBrain) Answers(ctx context.Context, project string) ([]api.Answer, error) {
	res, err := b.c.Answers(ctx, strings.ToLower(project), 0)
	if se := (*brainclient.StatusError)(nil); errors.As(err, &se) && se.Status == http.StatusNotFound {
		return nil, nil
	}
	return res.Answers, err
}
