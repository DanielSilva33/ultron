package domain

// CtxClass indexes a source class of a call's input context.
type CtxClass int

const (
	CtxSystem CtxClass = iota
	CtxTools
	CtxClaudeMD
	CtxSkills
	CtxLessons
	CtxFileRead
	CtxToolOutput
	CtxBrief
	CtxHandback
	CtxAssistant
	NumCtxClasses
)

// CtxClassNames are the api_usage column suffixes, in CtxClass order.
var CtxClassNames = [NumCtxClasses]string{"system", "tools", "claude_md", "skills", "lessons",
	"file_read", "tool_output", "brief", "handback", "assistant"}

// CtxMethod says how a row's classes were computed.
type CtxMethod string

const (
	CtxChain CtxMethod = "chain" // the request chain was rebuilt from the transcript
	CtxNone  CtxMethod = "none"  // the edge tried and could not: classes stay NULL
)

// Ctx is a call's input split into estimated tokens per class. A nil *Ctx on
// a row means the edge did not attribute it.
type Ctx struct {
	Method CtxMethod
	N      [NumCtxClasses]int64
	// ResolvedPM is the per mille of the chain's computed hashes that resolved,
	// chain only; nil when the edge did not report it. An int64 like
	// the counts, so an out-of-range share fails Valid, not the batch decode.
	ResolvedPM *int64
}

// MaxCtxCount keeps a class count inside the INTEGER column.
const MaxCtxCount = 1<<31 - 1

// MaxResolvedPM is ResolvedPM's upper bound: every hash resolved.
const MaxResolvedPM = 1000

// Valid is the brain's bar for a ctx: a known method, counts in
// 0..MaxCtxCount, none with every count zero and no share, a share in
// 0..MaxResolvedPM.
func (c Ctx) Valid() bool {
	if c.Method != CtxChain && c.Method != CtxNone {
		return false
	}
	if p := c.ResolvedPM; p != nil && (c.Method != CtxChain || *p < 0 || *p > MaxResolvedPM) {
		return false
	}
	for _, n := range c.N {
		if n < 0 || n > MaxCtxCount || c.Method == CtxNone && n != 0 {
			return false
		}
	}
	return true
}

func (c Ctx) Sum() int64 {
	var s int64
	for _, n := range c.N {
		s += n
	}
	return s
}

// MaxHarnessVersion bounds UsageRow.HarnessVersion (api_usage.harness_version).
const MaxHarnessVersion = 32

// ValidHarnessVersion is the bar for a transcript's harness version, on the
// edge and the brain: 1..32 bytes of [0-9A-Za-z.+-].
func ValidHarnessVersion(s string) bool {
	if s == "" || len(s) > MaxHarnessVersion {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '.', c == '+', c == '-':
		default:
			return false
		}
	}
	return true
}
