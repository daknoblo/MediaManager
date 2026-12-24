package acquisition

import (
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

func TestEntriesOfConcealedDownloads(t *testing.T) {
	long := strings.Repeat("Glasshouse ", 25)
	for release, entry := range map[string]string{
		"Glasshouse.2015.1080p-GRP":            "in/Glasshouse 2015 1080p-GRP",
		"Glasshouse.2015.1080p-GRP{{pw}}":      "in/Glasshouse.2015.1080p-GRP.1",
		"Glasshouse: The House 2015 1080p-GRP": "in/Glasshouse The House 2015 1080p-GRP",
		"Glasshouse.2015.1080p-GRP?":           "in/Glasshouse.2015.1080p-GRP.mkv",
		"???":                                  "in/MediaManager 7",
		long:                                   "in/" + jobName(store.Download{ID: 7, Release: long}),
	} {
		c := NewConcealment([]string{jobName(store.Download{ID: 7, Release: release})}, nil)
		if !c.Of(entry) {
			t.Errorf("%q is not recognized as %q", entry, release)
		}
		if c.Of("in/Something else") {
			t.Errorf("%q conceals everything", release)
		}
	}
	if (Concealment{}).Of("in/???") || NewConcealment(nil, nil).Of("in/a") {
		t.Error("nothing is concealed")
	}
}

// Somebody else can request the same release later, and then it is theirs.
func TestWhoseEntryItIs(t *testing.T) {
	const release, entry = "Glasshouse.2015.1080p-GRP", "in/Glasshouse.2015.1080p-GRP"
	folders := []domain.Folder{{Path: "in", Role: domain.RoleDownload}}
	d := func(concealed bool, state domain.DownloadState, storage string) store.Download {
		return store.Download{Release: release, Concealed: concealed, State: state, Storage: storage}
	}
	theirs := d(false, domain.DownloadDone, "/data/"+entry)
	theirs.FinishedAt = time.Unix(1, 0)
	numbered := d(false, domain.DownloadDone, "/data/"+entry+".1")
	numbered.FinishedAt = time.Unix(1, 0)
	for name, c := range map[string]struct {
		list []store.Download
		want bool
	}{
		"somebody else has another place": {[]store.Download{d(true, domain.DownloadGone, ""), numbered}, true},
		"lost, but this is of others":     {[]store.Download{d(true, domain.DownloadGone, ""), theirs}, false},
		"of others before it got lost":    {[]store.Download{d(true, domain.DownloadGone, ""), theirs, d(true, domain.DownloadGone, "")}, false},
		"and concealed at the same place": {[]store.Download{d(true, domain.DownloadGone, ""), theirs, d(true, domain.DownloadDone, "/data/"+entry)}, true},
		"requested":                       {[]store.Download{d(true, domain.DownloadWaiting, "")}, true},
		"done":                            {[]store.Download{d(true, domain.DownloadDone, "/data/"+entry)}, true},
		"done elsewhere":                  {[]store.Download{d(true, domain.DownloadDone, "/data/in/Other")}, false},
		"given up, or lost by SABnzbd":    {[]store.Download{d(true, domain.DownloadGone, "")}, true},
		"somebody else loads it later":    {[]store.Download{d(true, domain.DownloadDone, "/data/"+entry), d(false, domain.DownloadRunning, "")}, true},
		"somebody else gives it up again": {[]store.Download{d(true, domain.DownloadRunning, ""), d(false, domain.DownloadCancelled, "")}, true},
		"somebody else has it later":      {[]store.Download{d(true, domain.DownloadDone, "/data/"+entry), d(false, domain.DownloadDone, "/data/"+entry)}, false},
		"and then concealed once more":    {[]store.Download{d(true, domain.DownloadDone, "/data/"+entry), d(false, domain.DownloadDone, "/data/"+entry), d(true, domain.DownloadRunning, "")}, true},
		"without a place of its own":      {[]store.Download{d(true, domain.DownloadDone, "/data/in")}, true},
		"at a path nobody knows here":     {[]store.Download{d(true, domain.DownloadDone, "/other/"+release)}, true},
	} {
		if got := concealment("/data", folders, c.list).Of(entry); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
