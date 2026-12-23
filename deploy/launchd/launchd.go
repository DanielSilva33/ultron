// Package launchd holds the templates that code installs.
package launchd

import (
	"bytes"
	_ "embed"
	"encoding/xml"
	"strings"
)

// The jobs of a home, which `ultron install` sets up.
var (
	//go:embed dev.ultron.agent.plist
	Agent string
	//go:embed dev.ultron.index.plist
	Index string
	//go:embed dev.ultron.backup.plist
	Backup string
)

// Lane is the template of one project's task loop.
//
//go:embed dev.ultron.lane.plist
var Lane string

// WithHome gives the lane's service the home it reads, for one that is not
// the default; that one's service stays as it is installed.
func WithHome(lane string) string {
	const at = "\t<key>RunAtLoad</key>\n"
	return strings.Replace(lane, at, "\t<key>EnvironmentVariables</key>\n\t<dict>\n\t\t<key>ULTRON_HOME</key>\n\t\t<string>__ULTRON_HOME__</string>\n\t</dict>\n"+at, 1)
}

// WithUserHome gives a job the HOME its install had. launchd gives it the
// login home, where it would read another home's transcripts.
func WithUserHome(job string) string {
	const env, last = "\t<key>EnvironmentVariables</key>\n\t<dict>\n", "\t<key>RunAtLoad</key>\n"
	if !strings.Contains(job, env) {
		job = strings.Replace(job, last, env+"\t</dict>\n"+last, 1)
	}
	return strings.Replace(job, env, env+"\t\t<key>HOME</key>\n\t\t<string>__HOME__</string>\n", 1)
}

// Fill puts escaped values in the place of a template's __KEYS__.
func Fill(template string, values map[string]string) ([]byte, error) {
	line := []string{}
	for k, v := range values {
		var b bytes.Buffer
		if err := xml.EscapeText(&b, []byte(v)); err != nil {
			return nil, err
		}
		line = append(line, k, b.String())
	}
	return []byte(strings.NewReplacer(line...).Replace(template)), nil
}
