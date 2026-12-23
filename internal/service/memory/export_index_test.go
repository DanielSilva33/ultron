package memory

import (
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
)

// An index root may hold the export. A row a model wrote would come back as a
// trusted doc, with nothing that says where it is from.
func TestAnExportedHarvestedRowIsNotIndexed(t *testing.T) {
	m := domain.Memory{ID: "mem_01ARZ3NDEKTSV4RRFFQ69G5FAV", Kind: domain.KindFact, Scope: "project:demo-app", Title: "Port", Body: "The port is 5441.", Origin: "agent"}
	skipped := func(edit func(*domain.Memory)) bool {
		m := m
		edit(&m)
		return docindex.Prepare("notes/m.md", string(marshalExport(m))).Skip
	}
	if skipped(func(*domain.Memory) {}) {
		t.Error("an agent's row was left out")
	}
	if !skipped(func(m *domain.Memory) { m.Origin = domain.OriginHarvester }) {
		t.Error("a harvested row was indexed")
	}
	if !skipped(func(m *domain.Memory) { m.Origin, m.ClaimedOrigin = domain.OriginImport, domain.OriginHarvester }) {
		t.Error("an import of a harvested row was indexed")
	}
	if docindex.Prepare("notes/n.md", "---\norigin: harvester\n---\nA note about farm machines.\n").Skip {
		t.Error("a note of his own was left out")
	}
}
