package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
)

const (
	maxExportFile  = 64 << 10
	maxExportFiles = 50000
)

var frontKeyRE = regexp.MustCompile(`^[a-z0-9_]+$`)

// exportPath is <scope>/<kind>/<id>-<slug>.md, the scope split at its colon.
// Every part is validated text, so none can climb out of the export folder.
func exportPath(m domain.Memory) string {
	var slug []byte
	for _, r := range strings.ToLower(m.Title) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			slug = append(slug, byte(r))
		case len(slug) > 0 && slug[len(slug)-1] != '-':
			slug = append(slug, '-')
		}
	}
	if len(slug) > 48 {
		slug = slug[:48]
	}
	s := strings.Trim(string(slug), "-")
	if s == "" {
		s = "memory"
	}
	return filepath.Join(filepath.FromSlash(strings.ReplaceAll(m.Scope, ":", "/")), m.Kind, m.ID+"-"+s+".md")
}

// marshalExport writes the frontmatter as `key: <JSON value>` lines, one per
// field in canonical order, then the body. A JSON value is one line and reads
// as YAML, so the file is exact and still opens as a note.
func marshalExport(m domain.Memory) []byte {
	m = m.Canon()
	body := m.Body
	m.Body = ""
	dec := json.NewDecoder(bytes.NewReader(m.JSON()))
	_, _ = dec.Token()
	var buf bytes.Buffer
	buf.WriteString("---\n")
	for dec.More() {
		k, _ := dec.Token()
		var v json.RawMessage
		_ = dec.Decode(&v)
		if k != "body" {
			fmt.Fprintf(&buf, "%s: %s\n", k, v)
		}
	}
	sum := sha256.Sum256([]byte(body))
	fmt.Fprintf(&buf, "body_sha256: %q\n---\n%s\n", hex.EncodeToString(sum[:]), body)
	return buf.Bytes()
}

func parseExport(b []byte) (m domain.Memory, err error) {
	rest, ok := strings.CutPrefix(string(b), "---\n")
	head, body, ok2 := strings.Cut(rest, "\n---\n")
	body, ok3 := strings.CutSuffix(body, "\n")
	if !ok || !ok2 || !ok3 {
		return m, errors.New("no frontmatter")
	}
	var (
		obj  bytes.Buffer
		sum  string
		seen = map[string]bool{}
	)
	obj.WriteByte('{')
	for _, line := range strings.Split(head, "\n") {
		k, v, ok := strings.Cut(line, ": ")
		if !ok || !frontKeyRE.MatchString(k) || seen[k] || k == "body" {
			return m, errors.New("bad frontmatter line")
		}
		seen[k] = true
		if k == "body_sha256" {
			if err := json.Unmarshal([]byte(v), &sum); err != nil {
				return m, errors.New("bad body_sha256")
			}
			continue
		}
		if obj.Len() > 1 {
			obj.WriteByte(',')
		}
		fmt.Fprintf(&obj, "%q:%s", k, v)
	}
	obj.WriteByte('}')
	dec := json.NewDecoder(&obj)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, errors.New("bad frontmatter value")
	}
	if _, err := dec.Token(); err != io.EOF {
		return m, errors.New("bad frontmatter")
	}
	if got := sha256.Sum256([]byte(body)); hex.EncodeToString(got[:]) != sum {
		return m, errors.New("body does not match body_sha256")
	}
	m.Body = body
	return m, nil
}

// readExport parses every regular .md under dir. Symlinks are never followed.
func readExport(dir string) ([]domain.Memory, error) {
	var out []domain.Memory
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), ".md") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		if info, err := d.Info(); err != nil || info.Size() > maxExportFile {
			return fmt.Errorf("%s: unreadable or over %d bytes", rel, maxExportFile)
		}
		if len(out) == maxExportFiles {
			return fmt.Errorf("over %d files", maxExportFiles)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		m, err := parseExport(b)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		out = append(out, m)
		return nil
	})
	return out, err
}

// pruneExport removes every .md under dir that keep does not hold.
func pruneExport(dir string, keep func(rel string) bool) error {
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".md") {
			return err
		}
		if rel, _ := filepath.Rel(dir, path); !keep(rel) {
			return os.Remove(path)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
