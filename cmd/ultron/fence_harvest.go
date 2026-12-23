package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/DanielSilva33/ultron/internal/edge/fence"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// harvestPorts is where a start looks for a loopback port of its own: every
// role has at least one, and the engine uses none.
var harvestPorts = fence.Ports{First: 47300, Count: 40}

// harvestTools is every tools folder of the block by its real path, and the
// PATH they make: each folder and the bin in it.
func harvestTools(c config.Harvest) (tools, path []string, err error) {
	for _, t := range c.Tools {
		if t, err = filepath.EvalSymlinks(t); err != nil {
			return nil, nil, fmt.Errorf("harvest: tools: %w", err)
		}
		tools, path = append(tools, t), append(path, t)
		if bin, err := filepath.EvalSymlinks(filepath.Join(t, "bin")); err == nil && inside(bin, t) {
			path = append(path, bin)
		}
	}
	return tools, path, nil
}

// newHarvestStart is the start of the harvest's engine. It has no project:
// where the others name one it names an empty folder, so every rule holds for
// it as it is. The grants are the block's, on or off.
func newHarvestStart(userHome, home, dir string) (st fenceStart, err error) {
	u, err := config.LoadUser(home)
	if err != nil {
		return st, err
	}
	c, err := u.HarvestConfig()
	if err != nil {
		return st, err
	}
	if len(c.Tools) == 0 {
		return st, errors.New("the harvest block of config.json names no tools")
	}
	if userHome, err = filepath.EvalSymlinks(userHome); err != nil {
		return st, err
	}
	root, err := realPath(config.HarvestHome(userHome))
	if err != nil {
		return st, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return st, err
	}
	none := filepath.Join(root, "none")
	if err := os.MkdirAll(none, 0o700); err != nil {
		return st, err
	}
	// Both are read whole by what runs: a symlink or a file in one would be
	// a grant nobody made.
	for _, d := range []string{dir, none} {
		if fi, err := os.Lstat(d); err != nil {
			return st, err
		} else if !fi.IsDir() {
			return st, fmt.Errorf("%s is not a folder", d)
		}
		if es, err := os.ReadDir(d); err != nil {
			return st, err
		} else if len(es) > 0 {
			return st, fmt.Errorf("%s is not empty", d)
		}
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return st, err
	}
	if filepath.Dir(dir) != filepath.Join(root, "work") {
		return st, fmt.Errorf("--dir %s is not a folder of %s", dir, filepath.Join(root, "work"))
	}
	s := fence.Spec{Role: fence.RoleHarvest, Home: userHome, Repo: none, Dir: dir, Cache: filepath.Join(root, "cache"),
		Run: filepath.Join(root, "run", fmt.Sprintf("harvest-%d-%s", os.Getpid(), strings.ToLower(rand.Text()[:8])))}
	if s.Tools, s.Path, err = harvestTools(c); err != nil {
		return st, err
	}
	for _, path := range []string{filepath.Join(userHome, ".config", "ultron"), home} {
		if path, err = realPath(path); err != nil {
			return st, err
		}
		s.Deny = append(s.Deny, path)
	}
	for port := harvestPorts.First; port < harvestPorts.First+harvestPorts.Count; port++ {
		s.Ports = fence.Ports{First: port, Count: 1}
		if err = portsFree(s.Ports); err == nil {
			break
		}
	}
	if err != nil {
		return st, err
	}
	return fenceStart{spec: s, journal: filepath.Join(root, "egress.jsonl"), login: config.LaneLoginPath(home)}, nil
}
