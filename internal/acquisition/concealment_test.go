package acquisition

import (
	"strings"
	"testing"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

func TestEntriesOfConcealedDownloads(t *testing.T) {
	t.Parallel()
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
		if !c.Of(entry, time.Now()) {
			t.Errorf("%q is not recognized as %q", entry, release)
		}
		if c.Of("in/Something else", time.Now()) {
			t.Errorf("%q conceals everything", release)
		}
	}
	if (Concealment{}).Of("in/???", time.Now()) || NewConcealment(nil, nil).Of("in/a", time.Now()) {
		t.Error("nothing is concealed")
	}
}

// Somebody else can request the same release later, and then it is theirs.
func TestWhoseEntryItIs(t *testing.T) {
	t.Parallel()
	const release, entry = "Glasshouse.2015.1080p-GRP", "in/Glasshouse.2015.1080p-GRP"
	folders := []domain.Folder{{Path: "in", Role: domain.RoleDownload}}
	at := int64(0)
	d := func(concealed bool, state domain.DownloadState, storage string) store.Download {
		at += 2 // each one later than the one before
		return store.Download{Release: release, Concealed: concealed, State: state, Storage: storage, CreatedAt: time.Unix(at, 0), FinishedAt: time.Unix(at+1, 0)}
	}
	for name, c := range map[string]struct {
		list []store.Download
		want bool
	}{
		"somebody else has another place": {[]store.Download{d(true, domain.DownloadGone, ""), d(false, domain.DownloadDone, "/data/"+entry+".1")}, true},
		"lost, but this is of others":     {[]store.Download{d(true, domain.DownloadGone, ""), d(false, domain.DownloadDone, "/data/"+entry)}, false},
		"of others before it got lost":    {[]store.Download{d(true, domain.DownloadGone, ""), d(false, domain.DownloadDone, "/data/"+entry), d(true, domain.DownloadGone, "")}, true},
		"and concealed at the same place": {[]store.Download{d(true, domain.DownloadGone, ""), d(false, domain.DownloadDone, "/data/"+entry), d(true, domain.DownloadDone, "/data/"+entry)}, true},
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
		if got := concealment("/data", folders, c.list).Of(entry, time.Unix(200, 0)); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	// What was there before is not of the job.
	later := concealment("/data", folders, []store.Download{{Release: release, Concealed: true, State: domain.DownloadGone, CreatedAt: time.Unix(100, 0)}})
	if later.Of(entry, time.Unix(50, 0)) || !later.Of(entry, time.Unix(150, 0)) {
		t.Error("the order in time does not count")
	}
	again := concealment("/data", folders, []store.Download{
		{Release: release, Concealed: true, State: domain.DownloadGone, CreatedAt: time.Unix(100, 0)},
		{Release: release, Concealed: true, State: domain.DownloadCancelled, CreatedAt: time.Unix(300, 0)},
	})
	if again.Of(entry, time.Unix(50, 0)) || !again.Of(entry, time.Unix(150, 0)) || !again.Of(entry, time.Unix(350, 0)) {
		t.Error("requesting it again uncovers the first download")
	}
}
