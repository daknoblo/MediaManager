package quality

import (
	"slices"
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
)

type spec struct {
	gb        float64
	width     int
	height    int
	codec     string
	rng       string
	languages []string
	minutes   float64
	channels  int
}

func file(id int64, s spec) *domain.File {
	f := &domain.File{ID: id, Size: int64(s.gb * 1e9), Confirmed: true, Probe: domain.ProbeOK, Tech: domain.Technical{Width: s.width, Height: s.height, Codec: s.codec, Range: s.rng, Duration: 6000}}
	if s.minutes > 0 {
		f.Tech.Duration = s.minutes * 60
	}
	if s.languages == nil {
		s.languages = []string{"de"}
	}
	for _, l := range s.languages {
		f.Tech.Audio = append(f.Tech.Audio, domain.Track{Language: l, Channels: max(s.channels, 2)})
	}
	return f
}

func codes(notes []Note) []string {
	var out []string
	for _, n := range notes {
		out = append(out, n.Code)
	}
	return out
}

func TestSuggestions(t *testing.T) {
	keep := Defaults()
	for name, test := range map[string]struct {
		profile Profile
		files   []*domain.File
		keep    int64
		reason  string
		blocked string
		saving  float64
	}{
		"smaller with the same picture": {keep, []*domain.File{
			file(1, spec{gb: 12, width: 1920, height: 1080, codec: "h264"}), file(2, spec{gb: 5, width: 1920, height: 1080, codec: "hevc"})}, 2, ReasonSmallest, "", 12},
		"smaller but fewer lines": {keep, []*domain.File{
			file(1, spec{gb: 12, width: 1920, height: 1080}), file(2, spec{gb: 3, width: 1280, height: 720})}, 1, ReasonOnlyFit, "", 3},
		"fewer lines are enough": {Profile{Height: 720}, []*domain.File{
			file(1, spec{gb: 12, width: 1920, height: 1080}), file(2, spec{gb: 3, width: 1280, height: 720})}, 2, ReasonSmallest, "", 12},
		"cropped bars are no loss": {keep, []*domain.File{
			file(1, spec{gb: 12, width: 1920, height: 1080}), file(2, spec{gb: 8, width: 1920, height: 800})}, 2, ReasonSmallest, "", 12},
		"high dynamic range is kept": {keep, []*domain.File{
			file(1, spec{gb: 20, width: 3840, height: 2160, rng: domain.RangePQ}), file(2, spec{gb: 9, width: 3840, height: 2160, rng: domain.RangeSDR})}, 1, ReasonOnlyFit, "", 9},
		"unless nobody cares": {Profile{}, []*domain.File{
			file(1, spec{gb: 20, width: 3840, height: 2160, rng: domain.RangePQ}), file(2, spec{gb: 9, width: 3840, height: 2160, rng: domain.RangeSDR})}, 2, ReasonSmallest, "", 20},
		"language": {Profile{Language: "de"}, []*domain.File{
			file(1, spec{gb: 9, width: 1920, height: 1080, languages: []string{"de", "en"}}), file(2, spec{gb: 4, width: 1920, height: 1080, languages: []string{"en"}})}, 1, ReasonOnlyFit, "", 4},
		"a language nobody has is not demanded": {Profile{Language: "fr"}, []*domain.File{
			file(1, spec{gb: 9, width: 1920, height: 1080}), file(2, spec{gb: 4, width: 1920, height: 1080})}, 2, ReasonSmallest, "", 9},
		"all languages": {Profile{KeepLanguages: true}, []*domain.File{
			file(1, spec{gb: 9, width: 1920, height: 1080, languages: []string{"de", "en"}}), file(2, spec{gb: 4, width: 1920, height: 1080})}, 1, ReasonOnlyFit, "", 4},
		"hardly larger but better": {keep, []*domain.File{
			file(1, spec{gb: 10, width: 1920, height: 1080}), file(2, spec{gb: 10.3, width: 1920, height: 1080, channels: 6})}, 2, ReasonBetter, "", 10},
		"identical": {keep, []*domain.File{
			file(1, spec{gb: 10, width: 1920, height: 1080}), file(2, spec{gb: 10, width: 1920, height: 1080})}, 1, ReasonEqualSize, "", 10},
		"another length can be another cut": {keep, []*domain.File{
			file(1, spec{gb: 12, width: 1920, height: 1080, minutes: 100}), file(2, spec{gb: 5, width: 1920, height: 1080, minutes: 118})}, 0, "", BlockedLength, 0},
		"television speed is no other cut": {keep, []*domain.File{
			file(1, spec{gb: 12, width: 1920, height: 1080, minutes: 100}), file(2, spec{gb: 5, width: 1920, height: 1080, minutes: 96})}, 2, ReasonSmallest, "", 12},
		"each lacks something": {Profile{Language: "de", KeepRange: true}, []*domain.File{
			file(1, spec{gb: 12, width: 3840, height: 2160, rng: domain.RangePQ, languages: []string{"en"}}), file(2, spec{gb: 5, width: 3840, height: 2160, rng: domain.RangeSDR})}, 0, "", BlockedProfile, 0},
	} {
		got := test.profile.Suggest(test.files)
		var id int64
		if got.Keep != nil {
			id = got.Keep.ID
			if got.Files[0].File != got.Keep {
				t.Errorf("%s: the suggested file is not first", name)
			}
		}
		if id != test.keep || got.Reason != test.reason || got.Blocked != test.blocked || got.Saving != int64(test.saving*1e9) {
			t.Errorf("%s: keep %d, reason %q, blocked %q, saving %d", name, id, got.Reason, got.Blocked, got.Saving)
		}
	}
}

func TestNothingIsSuggestedOnUncertainGrounds(t *testing.T) {
	pair := func() []*domain.File {
		return []*domain.File{file(1, spec{gb: 12, width: 1920, height: 1080}), file(2, spec{gb: 5, width: 1920, height: 1080})}
	}
	for want, change := range map[string]func(*domain.File){
		BlockedUnread:      func(f *domain.File) { f.Probe = domain.ProbeRetry },
		BlockedUnconfirmed: func(f *domain.File) { f.Confirmed = false },
	} {
		files := pair()
		change(files[1])
		if got := Defaults().Suggest(files); got.Keep != nil || got.Blocked != want || got.Saving != 0 {
			t.Errorf("%s: %+v", want, got)
		}
	}
	files := pair()
	files[0].Tech.Duration = 0
	if got := Defaults().Suggest(files); got.Keep != nil || got.Blocked != BlockedUnread {
		t.Errorf("without a length: %+v", got)
	}
	if got := Defaults().Suggest(pair()[:1]); got.Keep != nil || got.Saving != 0 {
		t.Errorf("a single file: %+v", got)
	}
}

func TestReasonsNameWhatIsMissingAndWhatWouldBeLost(t *testing.T) {
	big := file(1, spec{gb: 30, width: 3840, height: 2160, codec: "hevc", rng: domain.RangePQ, languages: []string{"de", "en"}, channels: 8})
	big.Tech.Subtitles = []domain.Track{{Language: "de"}, {Language: "de"}}
	small := file(2, spec{gb: 4, width: 1920, height: 1080, codec: "hevc", rng: domain.RangeSDR})
	got := Profile{Height: 1080}.Suggest([]*domain.File{big, small})
	if got.Keep != small || !slices.Equal(codes(got.Files[1].Extra), []string{MoreHeight, MoreRange, MoreLanguage, MoreChannels, MoreSubtitles}) {
		t.Errorf("%+v", got.Files[1].Extra)
	}
	got = Profile{Height: 2160, KeepRange: true, KeepLanguages: true, Codec: "av1"}.Suggest([]*domain.File{big, small})
	if got.Keep != big || !slices.Equal(codes(got.Files[1].Notes), []string{LowerHeight, LowerRange, LostLanguage}) {
		t.Errorf("%+v", got.Files)
	}
	// Dolby Vision is more than HDR10, although the profile accepts both.
	big.Tech.Range, small.Tech.Range = domain.RangeDV, domain.RangePQ
	got = Profile{Height: 1080, KeepRange: true}.Suggest([]*domain.File{big, small})
	if got.Keep != small || !slices.Contains(codes(got.Files[1].Extra), MoreRange) {
		t.Errorf("%+v", got.Files[1].Extra)
	}
	small.Tech.Range = domain.RangeSDR
	// A file alone is measured by the profile only.
	if notes := codes(Profile{Height: 2160, Language: "fr", Codec: "av1"}.Check(small, nil)); !slices.Equal(notes, []string{LowerHeight, NoLanguage, OtherCodec}) {
		t.Errorf("%v", notes)
	}
	if notes := (Profile{Height: 720, Exact: true}).Check(small, nil); !slices.Equal(codes(notes), []string{HigherHeight}) {
		t.Errorf("%v", notes)
	}
}
