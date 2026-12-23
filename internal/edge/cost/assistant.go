package cost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/attr"
)

// Assistant sums what a run's calls generated, by content block, in bytes.
// Thinking is the visible thinking text; a block that carries only a
// signature (thinking omitted from the transcript) adds to Signature only.
type Assistant struct {
	Messages, Output                     int64 // Output: the messages' output tokens
	Thinking, Signature, ToolInput, Text int64
}

// Tokens per byte of generated content, from the fits in package attr: text is prose;
// tool input is assistant content (the tool JSON fit is for tool schemas).
var (
	textTokensPerByte = attr.TokensPerByte(domain.CtxSystem)
	toolTokensPerByte = attr.TokensPerByte(domain.CtxAssistant)
)

// Estimate splits the output tokens: tool input and text by their bytes,
// thinking the rest. The API reports output tokens whole and the transcript
// keeps a signature, not the thinking, so thinking is never counted from
// bytes. When the visible estimate exceeds the output, it scales down to it.
func (a Assistant) Estimate() (thinking, toolInput, text int64) {
	tool := float64(a.ToolInput) * toolTokensPerByte
	txt := float64(a.Text) * textTokensPerByte
	if vis := tool + txt; vis > float64(a.Output) {
		tool, txt = tool*float64(a.Output)/vis, txt*float64(a.Output)/vis
	}
	toolInput, text = int64(math.Round(tool)), int64(math.Round(txt))
	return max(a.Output-toolInput-text, 0), toolInput, text
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
}

type asstLine struct {
	Type    string `json:"type"`
	Message struct {
		ID      string  `json:"id"`
		Model   string  `json:"model"`
		Content []block `json:"content"`
		Usage   *struct {
			Output int64 `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

var assistantKey = []byte(`"type":"assistant"`)

// ReadAssistant sums one transcript's assistant blocks into a. A message
// owned by an earlier transcript (owner set, another path) is skipped: a
// resumed session copies its messages, the first transcript owns each. Each
// block is its own line, so a message's lines add up; its output tokens
// repeat on every line and count once, at their largest.
func ReadAssistant(path string, owner map[string]string, a *Assistant) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	out := map[string]int64{}
	for {
		b, _, skipped, partial, err := edge.ReadLine(r, edge.MaxTranscriptLine)
		if err != nil {
			return err
		}
		if !skipped && len(b) > 0 && bytes.Contains(b, assistantKey) {
			var l asstLine
			if json.Unmarshal(b, &l) == nil && l.Type == "assistant" && l.Message.ID != "" &&
				!strings.HasPrefix(l.Message.Model, "<") {
				id := l.Message.ID
				if p, ok := owner[id]; !ok {
					owner[id] = path
					a.Messages++
				} else if p != path {
					continue
				}
				for _, c := range l.Message.Content {
					a.Thinking += int64(len(c.Thinking))
					a.Signature += int64(len(c.Signature))
					a.Text += int64(len(c.Text))
					if c.Type == "tool_use" {
						a.ToolInput += int64(len(c.Input) + len(c.Name))
					}
				}
				if u := l.Message.Usage; u != nil {
					out[id] = max(out[id], u.Output)
				}
			}
		}
		if partial {
			break
		}
	}
	for _, n := range out {
		a.Output += n
	}
	return nil
}

func (r *Report) printAssistant(out io.Writer) {
	if len(r.Asst) == 0 {
		return
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "assistant\tmessages\toutput\tthinking_B\tsignature_B\ttool_input_B\ttext_B\t~thinking\t~tool_input\t~text\t")
	var t Assistant
	for _, run := range slices.Sorted(maps.Keys(r.Asst)) {
		a := *r.Asst[run]
		t.Messages += a.Messages
		t.Output += a.Output
		t.Thinking += a.Thinking
		t.Signature += a.Signature
		t.ToolInput += a.ToolInput
		t.Text += a.Text
		fmt.Fprintf(tw, "%s\t%s\t\n", run, asstCols(a))
	}
	fmt.Fprintf(tw, "total\t%s\t\n", asstCols(t))
	tw.Flush()
	fmt.Fprintf(out, "assistant: ~ are estimated tokens; tool input %.3f and text %.3f tokens/byte, thinking = output - both (signature bytes are shown, never converted)\n",
		toolTokensPerByte, textTokensPerByte)
}

func asstCols(a Assistant) string {
	th, tool, txt := a.Estimate()
	o := float64(a.Output)
	return fmt.Sprintf("%d\t%d\t%d\t%d\t%d\t%d\t%d %s\t%d %s\t%d %s", a.Messages, a.Output, a.Thinking, a.Signature, a.ToolInput, a.Text,
		th, pct(float64(th), o), tool, pct(float64(tool), o), txt, pct(float64(txt), o))
}
