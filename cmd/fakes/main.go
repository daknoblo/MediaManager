// Command fakes answers like SABnzbd and Prowlarr, so that searching and loading can be
// tried out without either. Nothing is really loaded. Development tool.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/acquisition/fakes"
)

func main() {
	sabAt := flag.String("sabnzbd", "127.0.0.1:8095", "address of the fake SABnzbd")
	prowlarrAt := flag.String("prowlarr", "127.0.0.1:9695", "address of the fake Prowlarr")
	empty := flag.Bool("empty", false, "start without any job")
	root := flag.String("root", "/data", "where the fake SABnzbd sees the media folders; use the value of MM_MEDIA_DIR")
	flag.Parse()

	sab := fakes.NewSAB()
	sab.Root = *root
	if !*empty {
		sab.Queue = []*fakes.Job{{ID: "SABnzbd_nzo_other", Name: "Some.Other.Program.S01E01.1080p", Category: "*", Status: "Queued", Priority: "Normal", MB: 1400, Left: 1400}}
		sab.History = []*fakes.Job{
			{ID: "SABnzbd_nzo_done", Name: "An.Older.Download.2012.720p", Category: "*", Status: "Completed", Storage: *root + "/complete/An.Older.Download.2012.720p", MB: 2100},
			{ID: "SABnzbd_nzo_bad", Name: "A.Broken.One.2010.1080p", Category: "*", Status: "Failed", Failure: "Aborted, cannot be completed", MB: 5200},
		}
	}
	prowlarr := fakes.NewProwlarr(
		&fakes.Indexer{ID: 1, Name: "Example One", Movie: []string{"q", "tmdbId"}, TV: []string{"q", "season", "ep", "tvdbId"}, QueryLimit: 100, GrabLimit: 20, Queries: 12, Grabs: 3},
		&fakes.Indexer{ID: 2, Name: "Example Two", Movie: []string{"q"}, TV: []string{"q"}, QueryLimit: 25, GrabLimit: 5, Queries: 21, Grabs: 5},
		&fakes.Indexer{ID: 3, Name: "Example Three", Movie: []string{"q"}, TV: []string{"q"}, DisabledTill: time.Now().Add(2 * time.Hour)},
	)
	prowlarr.Answer = releases

	go func() {
		for range time.Tick(time.Second) {
			sab.Step(12)
		}
	}()
	fmt.Printf("SABnzbd:  http://%s   API key: %s\nProwlarr: http://%s   API key: %s\n", *sabAt, fakes.SABKey, *prowlarrAt, fakes.ProwlarrKey)
	failed := make(chan error, 2)
	go func() { failed <- http.ListenAndServe(*sabAt, sab) }()
	go func() { failed <- http.ListenAndServe(*prowlarrAt, prowlarr) }()
	log.Fatal(<-failed)
}

var part = regexp.MustCompile(`(?i)\{[a-z]+:[^}]*\}`)

// releases invents names that fit what was asked for.
func releases(q url.Values) []fakes.Offer {
	name := strings.Join(strings.Fields(part.ReplaceAllString(q.Get("query"), " ")), ".")
	if name == "" {
		name = "Unknown.Title.2001"
	}
	return []fakes.Offer{
		{Name: name + ".German.DL.1080p.WEB.x265-FAKE", Size: 3.9e9}, {Name: name + ".1080p.BluRay.x264-FAKE", Size: 9.8e9}, {Name: name + ".German.DL.2160p.WEB.HDR.x265-FAKE", Size: 17.4e9},
		{Name: name + ".720p.WEB.x264-FAKE", Size: 2.1e9}, {Name: name + ".TS.x264-FAKE", Size: 1.4e9},
	}
}
