package research

import (
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/unicode"
)

func TestPageTitle(t *testing.T) {
	enc := func(b []byte, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	pt := "Introdução à computação"
	latin := enc(charmap.ISO8859_1.NewEncoder().Bytes([]byte(page(pt))))
	for name, c := range map[string]struct{ body, charset, want string }{
		"utf-8":            {page(pt), "utf-8", pt},
		"header's":         {latin, "ISO-8859-1", pt},
		"page's own":       {`<meta http-equiv="Content-Type" content="text/html; charset=iso-8859-1">` + latin, "", pt},
		"none said":        {latin, "", pt},
		"unknown":          {page(pt), "x-nothing", pt},
		"shift_jis":        {enc(japanese.ShiftJIS.NewEncoder().Bytes([]byte(page("機械学習入門")))), "shift_jis", "機械学習入門"},
		"page's shift_jis": {`<meta charset="shift_jis">` + enc(japanese.ShiftJIS.NewEncoder().Bytes([]byte(page("機械学習入門")))), "", "機械学習入門"},
		"utf-16 by BOM":    {enc(unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().Bytes([]byte(page(pt)))), "utf-8", pt},
		"meta says utf-16": {`<meta charset="utf-16">` + page(pt), "", pt},
		"entities":         {page("Q&amp;A: 1 &lt; 2 &#8211; x"), "", "Q&A: 1 < 2 – x"},
		"attributes, case": {`<TITLE data-x="a>b">One</TITLE><title>Two</title>`, "", "One"},
		"lines":            {page("\n  A\n\t title \n"), "", "A title"},
		"comment":          {`<!-- <title>No</title> -->` + page("Yes"), "", "Yes"},
		"script":           {`<script>var a = "<title>No</title>"</script>` + page("Yes"), "", "Yes"},
		"svg":              {`<svg><title>No</title></svg>` + page("Yes"), "", "Yes"},
		"in a value":       {`<meta content="<title>No</title>">` + page("Yes"), "", "Yes"},
		"never closed":     {`<title>No`, "", ""},
		"other element":    {`<titlebar>No</titlebar>`, "", ""},
		"not UTF-8 before": {"<p>\xff\xe9\xc0</p>" + page("Yes"), "", "Yes"},
		"orders hidden":    {page("Do `rm`\u202e\u200b\u2028&#10;now&#96;&#x202e;"), "", "Do 'rm' now'"},
		"blanks hidden":    {page("a\ufe0fb\U000e0100c\u3164d\u115fe&#x2800;f"), "", "abcdef"},
		"empty":            {"", "", ""},
	} {
		if got := pageTitle([]byte(c.body), c.charset); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	long := pageTitle([]byte(page(strings.Repeat("é", 500))), "")
	if n := len([]rune(long)); n != titleMost {
		t.Errorf("%d characters", n)
	}
	l := good()
	if l.Title = long; l.fault() != "" {
		t.Errorf("a page's title breaks the rule of a field: %s", l.fault())
	}
}

func TestSameTitle(t *testing.T) {
	const paper = "Attention Is All You Need"
	for _, c := range []struct {
		claim, page, host string
		want              bool
	}{
		{paper, paper, "example.com", true},
		{paper, "attention is all you need | Example", "example.com", true},
		{paper, "[1706.03762] Attention Is All You Need", "arxiv.org", true},
		{paper + " (Vaswani et al., 2017)", "[1706.03762] Attention Is All You Need", "arxiv.org", true},
		{"But what is a neural network?", "But what is a neural network? | Deep learning chapter 1 - YouTube", "www.youtube.com", true},
		{"But what is a neural network? - YouTube", "But what is a neural network? | Deep learning chapter 1 - YouTube", "www.youtube.com", true},
		{"Introdução à Computação", "INTRODUCAO A COMPUTACAO – Site", "example.com", true},
		{"CS50", "CS50's Introduction to Computer Science | Harvard University", "pll.harvard.edu", true},
		{"CS50x: Introduction to Computer Science", "CS50x 2026", "cs50.harvard.edu", true},
		{"Distill", "Distill — Latest articles about machine learning", "distill.pub", true},
		{"Lecture 1: Introduction", "Lecture 01: Introduction | Example", "example.com", true},
		{"Algebra - MIT OpenCourseWare", "Algebra | Mathematics | MIT OpenCourseWare", "ocw.mit.edu", true},
		{"MIT OpenCourseWare", "MIT OpenCourseWare | Free Online Course Materials", "ocw.mit.edu", true},

		{paper, "Example", "example.com", false},
		{paper, "Home | Example", "example.com", false},
		{paper, "Deep Residual Learning for Image Recognition", "arxiv.org", false},
		{"Introduction to Algorithms", "Introduction to Machine Learning | Example", "example.com", false},
		{"Lecture 1: Introduction", "Lecture 2: Introduction | Example", "example.com", false},
		{"CS50x 2025: Introduction to Computer Science", "CS50x 2026", "cs50.harvard.edu", false},
		{"YouTube", "Some video - YouTube", "www.youtube.com", false},
		// The site's name in the claim is no evidence for the page.
		{"Linear Algebra | Khan Academy", "Khan Academy | Free Online Courses", "www.khanacademy.org", false},
		{"Linear Algebra Khan Academy", "Khan Academy", "www.khanacademy.org", false},
		{"Algebra | MIT OpenCourseWare", "MIT OpenCourseWare | Free Online Course Materials", "ocw.mit.edu", false},
		{"Algebra - MIT OpenCourseWare", "MIT OpenCourseWare", "ocw.mit.edu", false},
		{"Research on interpretability", "Research", "example.com", false},
		// A name the host spells in part, set apart anywhere in the claim.
		{"MIT OpenCourseWare: Algebra", "MIT OpenCourseWare | Free Online Course Materials", "ocw.mit.edu", false},
		{"Linear Algebra, MIT OpenCourseWare", "MIT OpenCourseWare", "ocw.mit.edu", false},
		{"Linear Algebra, MIT OpenCourseWare", "Linear Algebra | Mathematics | MIT OpenCourseWare", "ocw.mit.edu", true},
		{"MIT OpenCourseWare: Algebra", "Algebra | MIT OpenCourseWare", "ocw.mit.edu", true},
		// A longer part is a title, and the end of a host names no site.
		{"Stanford, CS231n Deep Learning for Computer Vision", "CS231n Deep Learning for Computer Vision", "cs231n.github.io", true},
		{"Generative AI, a primer", "Generative AI | Example", "example.ai", true},
		// A code counts beside numbers and the site's name only.
		{"CS50x: Introduction to Computer Science", "CS50x: Log in to continue", "cs50.harvard.edu", false},
		{"CS50x: Introduction to Computer Science", "CS50x | Page unavailable", "cs50.harvard.edu", false},
		{"CS50x: Introduction to Computer Science", "CS50x: Sign up", "cs50.harvard.edu", false},
		{"CS50x: Introduction to Computer Science", "CS50x 2026 - Harvard", "cs50.harvard.edu", true},
	} {
		if got := sameTitle(c.claim, c.page, c.host); got != c.want {
			t.Errorf("%q against %q: %v", c.claim, c.page, got)
		}
	}
}

// Titles as real pages gave them, beside what a session claimed for them.
func TestSameTitleOfRealPages(t *testing.T) {
	const (
		ai       = "CS50's Introduction to Artificial Intelligence with Python"
		nlp      = "Stanford CS 224N | Natural Language Processing with Deep Learning"
		vision   = "CS231n Deep Learning for Computer Vision"
		monosem  = "Scaling Monosemanticity: Extracting Interpretable Features from Claude 3 Sonnet"
		gpt      = "Let's build GPT: from scratch, in code, spelled out."
		arxiv    = "[1706.03762] Attention Is All You Need"
		figures  = "The Illustrated Transformer – Jay Alammar – Visualizing machine learning one concept at a time."
		agents   = "Building effective AI agents \\ Anthropic"
		neural   = "But what is a neural network? | Deep learning chapter 1"
		scratch  = "CS50x 2024 - Lecture 0 - Scratch"
		lectures = "CS50x: Lecture 0 - Scratch"
	)
	for _, c := range []struct {
		claim, page, host string
		want              bool
	}{
		{ai, ai, "cs50.harvard.edu", true},
		{nlp, nlp, "web.stanford.edu", true},
		{vision, vision, "cs231n.github.io", true},
		{"Attention Is All You Need", arxiv, "arxiv.org", true},
		{"The Illustrated Transformer", figures, "jalammar.github.io", true},
		{"Building Effective AI Agents", agents, "www.anthropic.com", true},
		{monosem, monosem, "transformer-circuits.pub", true},
		{"But what is a neural network?", neural, "www.youtube.com", true},
		{gpt, gpt, "www.youtube.com", true},
		{lectures, scratch, "www.youtube.com", true},

		{"Linear Algebra | Khan Academy", "Khan Academy", "www.khanacademy.org", false},
		{"A Completely Different Paper Title", "[1706.03762v1] Attention Is All You Need", "arxiv.org", false},
	} {
		if got := sameTitle(c.claim, c.page, c.host); got != c.want {
			t.Errorf("%q against %q: %v", c.claim, c.page, got)
		}
	}
}
