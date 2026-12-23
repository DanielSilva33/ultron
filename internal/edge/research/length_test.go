package research

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What YouTube answered on 2026-12-22 to this package's own client, cut to
// what is read. The same day a video's own page led that client to a robot
// check, and its player said "Error 153" and no length.
const (
	listURL     = "https://www.youtube.com/playlist?list=PLZHQObOWTQDNU6R1_67000Dx_ZCJB-3pi"
	inList      = "https://www.youtube.com/watch?v=aircAruvnKk" // its first video, 18:40
	alone       = "https://www.youtube.com/watch?v=_Lj4DOv-4wQ"
	aloneOEmbed = `{"title":"Redes Neurais - Fundamentos e deriva\u00e7\u00e3o do algoritmo de retropropaga\u00e7\u00e3o","author_name":"UNIVESP","type":"video","height":113,"width":200,"version":"1.0"}`
)

func recorded(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/playlist.html")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// youtubeWeb answers oEmbed for every address, and the playlist's page with list.
func youtubeWeb(t *testing.T, list http.HandlerFunc) *web {
	return newWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/oembed" && r.URL.Query().Get("url") == alone:
			fmt.Fprint(rw, aloneOEmbed)
		case r.URL.Path == "/oembed":
			fmt.Fprint(rw, `{"title":"Neural networks","author_name":"3Blue1Brown"}`)
		case "https://"+r.Host+r.URL.String() == listURL:
			list(rw, r)
		default:
			t.Errorf("asked %s%s", r.Host, r.URL)
		}
	})
}

func class(url string, claim Minutes) Link {
	l := video("Neural networks", "3Blue1Brown")
	l.URL, l.Minutes = url, claim
	return l
}

func TestAPlaylistGivesItsCountAndItsLength(t *testing.T) {
	body := recorded(t)
	w := youtubeWeb(t, func(rw http.ResponseWriter, r *http.Request) {
		if ua := r.UserAgent(); ua != "Mozilla/5.0 (compatible; link-checker/1.0)" || r.Header.Get("Cookie") != "" || r.Referer() != "" ||
			!strings.HasPrefix(r.Header.Get("Accept-Language"), "en,") {
			t.Errorf("asked with %v", r.Header)
		}
		fmt.Fprint(rw, body)
	})
	l := class(listURL, 0)
	l.Language = "pt-BR"
	k, d := w.one(t, l)
	// 3:37:34 over ten videos.
	if k.PageVideos != 10 || !k.MinutesChecked || k.PageMinutes != 218 || k.Minutes != 0 || k.CheckedBy != ByOEmbed || k.Status != 200 {
		t.Errorf("kept %+v, dropped %+v", k, d)
	}

	// A video the page shows no time of, or does not show: the count alone.
	for what, cut := range map[string]string{
		"live":      strings.Replace(body, `"18:40"`, `"LIVE"`, 1),
		"the first": strings.Replace(body, `"text": "10"`, `"text": "1,250"`, 1),
	} {
		body = cut
		k, _ = w.one(t, class(listURL, 90))
		if want := map[string]int{"live": 10, "the first": 1250}[what]; k.PageVideos != want || k.MinutesChecked || k.PageMinutes != 0 || k.Minutes != 90 {
			t.Errorf("%s: %+v", what, k)
		}
		body = recorded(t)
	}
}

func TestAVideoGetsItsLengthFromAPlaylistOfTheList(t *testing.T) {
	body := recorded(t)
	w := youtubeWeb(t, func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, body) })
	// The videos stand before the playlist: the order says nothing.
	kept, dropped, err := w.Check(t.Context(), []Link{class(inList, 25), class(alone, 20), class(listURL, 0)})
	if err != nil || len(kept) != 3 {
		t.Fatalf("kept %+v, dropped %+v, %v", kept, dropped, err)
	}
	if k := kept[0]; !k.MinutesChecked || k.PageMinutes != 19 || k.Minutes != 25 || k.PageVideos != 0 {
		t.Errorf("a video of the playlist: %+v", k)
	}
	if k := kept[1]; k.MinutesChecked || k.PageMinutes != 0 || k.Minutes != 20 {
		t.Errorf("a video of no playlist: %+v", k)
	}
	b, err := File{Links: kept}.JSON()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"minutes": 25`, `"minutes_checked": true`, `"page_minutes": 19`, `"minutes_checked": false`, `"page_videos": 10`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("no %s in %s", want, b)
		}
	}
}

func TestALengthThatDoesNotReadDropsNoLink(t *testing.T) {
	fine := recorded(t)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	for name, list := range map[string]http.HandlerFunc{
		"too many asked": func(rw http.ResponseWriter, _ *http.Request) {
			rw.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(rw, fine)
		},
		"robot check": func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Location", "https://www.example.com/sorry")
			rw.WriteHeader(http.StatusFound)
			fmt.Fprint(rw, fine)
		},
		"another page": func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, page("Neural networks")) },
		"broken data": func(rw http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(rw, fine[:len(fine)/2])
		},
		"past the bound": func(rw http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(rw, strings.Repeat(" ", pageMost)+fine)
		},
		"slow": func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-stop:
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := youtubeWeb(t, list)
			if name == "slow" {
				w.wait = 2 * time.Second
			}
			k, d := w.one(t, class(listURL, 200))
			if k.URL != listURL || k.Status != 200 || k.FinalURL != listURL || k.MinutesChecked || k.PageMinutes != 0 || k.PageVideos != 0 || k.Minutes != 200 {
				t.Errorf("kept %+v, dropped %+v", k, d)
			}
		})
	}
}

func TestOnlyBoundedNumbersLeaveThePage(t *testing.T) {
	for in, want := range map[string]int{
		"0:01": 1, "7:58": 478, "20:30": 1230, "1:02:03": 3723, "24:00:00": daySeconds, "90:00": 5400,
		"0:00": 0, "24:00:01": 0, "1:60:00": 0, "7:60": 0, "7:5": 0, "123:00": 0, "-7:58": 0, "7:58 x": 0, "LIVE": 0, "": 0, "7.58": 0,
	} {
		if got := seconds(in); got != want {
			t.Errorf("%q: %d, want %d", in, got, want)
		}
	}
	for in, want := range map[string]int{
		"1": 1, "10": 10, "1,250": 1250, "5,000": 5000, "5000": 5000,
		"0": 0, "5,001": 0, "5001": 0, "99999999999999999999": 0, "No videos": 0, "1.2K": 0, "-3": 0,
	} {
		b, _ := json.Marshal(in)
		body := strings.Replace(recorded(t), `"text": "10"`, `"text": `+string(b), 1)
		if got, _, _ := readPlaylist([]byte(body)); got != want {
			t.Errorf("%q videos: %d, want %d", in, got, want)
		}
	}
	for in, want := range map[int]int{1: 1, 89: 1, 90: 2, 1230: 21, 1266: 21} {
		if got := minutes(in); got != want {
			t.Errorf("%d seconds: %d minutes, want %d", in, got, want)
		}
	}
}

func TestAClaimedLengthRefusesNoAnswer(t *testing.T) {
	for in, want := range map[string]Minutes{
		`21`: 21, `20.5`: 21, `1440`: 1440, `1`: 1,
		`0`: 0, `-4`: 0, `1441`: 0, `1e300`: 0, `null`: 0, `"21 minutes"`: 0, `{"a":1}`: 0,
	} {
		b := strings.Replace(string(answer(t, good())), `"why":`, `"minutes":`+in+`,"why":`, 1)
		a, err := ReadAnswer([]byte(b))
		if err != nil || a.Links[0].Minutes != want {
			t.Errorf("%s: %+v %v, want %d", in, a, err, want)
		}
	}
}

// A list written before lengths were read, as the older program left it.
func TestAnOlderListStillReads(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	const old = `{"item":"DEMO-8","note":"Data","links":[{"url":"` + inList + `","title":"A","author":"B","kind":"video","language":"en","access":"free",` +
		`"summary":"C","why":"D","checked_by":"youtube-oembed","status":200,"final_url":"` + inList + `","page_title":"A","title_check":"matches",` +
		`"author_checked":true,"page_author":"B","checked_at":"2026-12-20T10:00:00Z"}],"dropped":[]}`
	if err := os.WriteFile(filepath.Join(dir, Dir, "DEMO-8.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Read(dir, "DEMO-8")
	if err != nil || f.Links[0].MinutesChecked || f.Links[0].PageMinutes != 0 || f.Links[0].Minutes != 0 || !f.Links[0].AuthorChecked {
		t.Fatalf("%+v %v", f, err)
	}
}

// A title is the uploader's text, and it comes before the data.
func TestATitleDoesNotHideTheLength(t *testing.T) {
	fine := recorded(t)
	videos, total, _ := readPlaylist([]byte(fine))
	named := strings.Replace(fine, "<title>", "<title>var ytInitialData = {} &lt;script&gt;var ytInitialData = {} ", 1)
	if v, n, _ := readPlaylist([]byte(named)); v != videos || n != total || total == 0 {
		t.Errorf("%d videos, %d seconds, want %d and %d", v, n, videos, total)
	}
	nonce := strings.Replace(fine, "<script>var", `<script nonce="abc">var`, 1)
	if v, _, _ := readPlaylist([]byte(nonce)); v != videos {
		t.Errorf("with a nonce: %d videos, want %d", v, videos)
	}
}
