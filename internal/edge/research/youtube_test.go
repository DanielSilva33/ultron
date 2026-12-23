package research

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

const watch = "https://www.youtube.com/watch?v=aBcDeFgH-_1"

func TestYouTubeHasOneSpelling(t *testing.T) {
	const list = "https://www.youtube.com/playlist?list=PLaBcDeFgH-_12"
	for in, want := range map[string]string{
		watch: watch,
		"https://youtube.com/watch?si=x&v=aBcDeFgH-_1&t=42s&list=PLaBcDeFgH-_12": watch,
		"https://m.youtube.com/watch/?v=aBcDeFgH-_1#x":                           watch,
		"https://youtu.be/aBcDeFgH-_1?si=track":                                  watch,
		"https://www.youtube.com/playlist?list=PLaBcDeFgH-_12&si=x":              list,

		"https://www.youtube.com/watch?v=short":                   "",
		"https://www.youtube.com/watch?v=aBcDeFgH-_1%26x":         "",
		"https://www.youtube.com/@channel":                        "",
		"https://www.youtube.com/shorts/aBcDeFgH-_1":              "",
		"https://www.youtube.com/playlist?v=aBcDeFgH-_1":          "",
		"https://www.youtube.com.example.com/watch?v=aBcDeFgH-_1": "",
		"https://example.com/watch?v=aBcDeFgH-_1":                 "",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := youtube(u); got != want || ok != (want != "") {
			t.Errorf("%s: %q %v, want %q", in, got, ok, want)
		}
	}
	short := good()
	short.URL = "https://youtu.be/aBcDeFgH-_1"
	long := good()
	long.URL = watch + "&t=1"
	if _, err := ReadAnswer(answer(t, short, long)); err == nil || err.Error() != "link 2: the url of link 1 again" {
		t.Errorf("two spellings of a video: %v", err)
	}
}

func video(title, author string) Link {
	l := good()
	l.URL, l.Title, l.Author, l.Kind = "https://youtu.be/aBcDeFgH-_1?si=track", title, author, kindVideo
	return l
}

func TestYouTubeIsCheckedByOEmbed(t *testing.T) {
	var body string
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.Host != "www.youtube.com" || r.URL.Path != "/oembed" || r.URL.Query().Get("url") != watch || r.URL.Query().Get("format") != "json" {
			t.Errorf("asked %s%s", r.Host, r.URL)
		}
		rw.Header().Set("Content-Type", "application/json")
		fmt.Fprint(rw, body)
	})
	say := func(title, author string) {
		b, _ := json.Marshal(map[string]any{"title": title, "author_name": author, "type": "video", "height": 113})
		body = string(b)
	}

	say("But what is a neural network? | Deep learning chapter 1", "3Blue1Brown")
	k, d := w.one(t, video("But what is a neural network?", "Grant Sanderson (3Blue1Brown)"))
	if k.URL != watch || k.FinalURL != watch || k.CheckedBy != ByOEmbed || k.Status != 200 || k.TitleCheck != TitleMatches ||
		!k.AuthorChecked || k.AuthorDiffers || k.PageAuthor != "3Blue1Brown" {
		t.Errorf("kept %+v, dropped %+v", k, d)
	}

	// Both are held against the claim, each on its own.
	k, _ = w.one(t, video("A lecture on compilers", "3Blue1Brown"))
	if k.TitleCheck != TitleDiffers || !k.AuthorChecked || k.AuthorDiffers {
		t.Errorf("another title: %+v", k)
	}
	k, _ = w.one(t, video("But what is a neural network?", "Stanford Online"))
	if k.TitleCheck != TitleMatches || !k.AuthorChecked || !k.AuthorDiffers {
		t.Errorf("another author: %+v", k)
	}

	// A video may be about an error page; its text is still not trusted.
	say("404 Not Found: `the`\n story", strings.Repeat("é", 300))
	k, d = w.one(t, video("404 Not Found: the story", "Someone"))
	if k.PageTitle != "404 Not Found: 'the' story" || len([]rune(k.PageAuthor)) != authorMost {
		t.Errorf("kept %+v, dropped %+v", k, d)
	}

	say("But what is a neural network?", "")
	k, _ = w.one(t, video("But what is a neural network?", "3Blue1Brown"))
	if k.CheckedBy != ByOEmbed || k.AuthorChecked || k.AuthorDiffers {
		t.Errorf("no author seen: %+v", k)
	}
}

func TestYouTubeRefusals(t *testing.T) {
	var status int
	var body string
	w := newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.Host != "www.youtube.com" { // where the robot check sends us
			fmt.Fprint(rw, `{"title":"But what is a neural network?","author_name":"3Blue1Brown"}`)
			return
		}
		if status == http.StatusFound {
			rw.Header().Set("Location", "https://www.example.com/sorry")
		}
		rw.WriteHeader(status)
		fmt.Fprint(rw, body)
	})
	const fine = `{"title":"But what is a neural network?","author_name":"3Blue1Brown"}`
	for _, c := range []struct {
		status    int
		body, why string
	}{
		{400, fine, "no such video"},
		{404, fine, "no such video"},
		{401, fine, "private"},
		{403, fine, "private"},
		{302, "", "not opened: YouTube answered 302"},
		{202, fine, "not opened: YouTube answered 202"},
		{429, fine, "not opened: YouTube answered 429"},
		{500, fine, "not opened: YouTube answered 500"},
		{200, "<html>", "does not read"},
		{200, `{"title":" ","author_name":"x"}`, "no title"},
		{200, `{"title":"` + strings.Repeat("x", oembedMost) + `"}`, "does not read"},
	} {
		status, body = c.status, c.body
		l := video("But what is a neural network?", "3Blue1Brown")
		k, d := w.one(t, l)
		if d.Status != c.status || !strings.Contains(d.Why, c.why) || d.URL != watch {
			t.Errorf("%d %.30s: kept %+v, dropped %+v, want %q", c.status, c.body, k, d, c.why)
		}
	}
	w.dialed = nil
	w.names["www.youtube.com"] = []string{"10.0.0.5"}
	if _, d := w.one(t, video("x", "y")); !strings.Contains(d.Why, "not a public address") || len(w.dialed) != 0 {
		t.Errorf("dropped %+v, dialed %v", d, w.dialed)
	}
}

func TestSameAuthor(t *testing.T) {
	for _, c := range []struct {
		claim, page string
		want        bool
	}{
		{"3Blue1Brown", "3blue1brown", true},
		{"Harvard CS50", "CS50", true},
		{"Stanford", "Stanford Online", true},
		{"Universidade de São Paulo", "Universidade de Sao Paulo USP", true},
		{"Grant M. Sanderson", "Grant Sanderson", true},
		{"MIT", "Smith", false},
		{"Stanford Online", "MIT OpenCourseWare", false},
		{"?", "Someone", false},
	} {
		if got := sameAuthor(c.claim, c.page); got != c.want {
			t.Errorf("%q against %q: %v", c.claim, c.page, got)
		}
	}
}
