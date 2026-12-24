package naming

import (
	"path"
	"slices"
	"strings"

	"github.com/daknoblo/MediaManager/internal/domain"
)

var (
	subtitles = map[string]bool{"srt": true, "ass": true, "ssa": true, "sub": true, "idx": true, "vtt": true, "sup": true, "smi": true, "usf": true, "ttml": true}
	archives  = map[string]bool{"rar": true, "zip": true, "7z": true, "tar": true, "gz": true, "tgz": true, "bz2": true, "xz": true, "zst": true, "iso": true, "img": true, "bin": true, "cue": true, "nrg": true, "mdf": true, "dmg": true}
	volume    = rx(`^(?:r[0-9]{2,3}|s[0-9]{2}|z[0-9]{2}|[0-9]{3}|part[0-9]+)$`)
	partial   = map[string]bool{"part": true, "partial": true, "tmp": true, "temp": true, "crdownload": true, "!ut": true, "!qb": true, "aria2": true, "download": true, "incomplete": true, "nzb": true}

	small  = map[string]string{"txt": RestJunk, "url": RestJunk, "nfo": RestJunk, "sfv": RestRepair, "md5": RestRepair, "srr": RestRepair, "srs": RestRepair}
	images = map[string]bool{"jpg": true, "jpeg": true, "png": true, "gif": true, "bmp": true, "webp": true}
	proofs = rx(edge + `(?:proof|screens?|screenshots?|screencaps?)` + stop)
)

// Rules by which a file next to a movie or an episode is worth nothing.
const (
	RestSample = "sample" // a short piece of what is there completely
	RestProof  = "proof"  // a picture of the release
	RestJunk   = "junk"   // a note or a link
	RestRepair = "repair" // checksums and repair data
)

const (
	mostSample  = 300 << 20
	mostPaper   = 1 << 20
	mostPicture = 10 << 20
	mostRepair  = 500 << 20
)

// Subtitle reports whether a file name has the extension of a subtitle.
func Subtitle(name string) bool { return subtitles[Extension(name)] }

// Sidecar reports whether files like this belong to a video of the same name.
func Sidecar(name string) bool { return Subtitle(name) || Extension(name) == "nfo" }

// Archive reports whether something is packed into a file. Nobody can tell from outside
// what is lost with it.
func Archive(name string) bool {
	return archives[Extension(name)] || volume.MatchString(Extension(name))
}

// Growing reports whether a file name says that another program still writes it.
func Growing(name string) bool { return partial[Extension(name)] || strings.HasPrefix(name, "._") }

// Remainder returns the rule by which a file of a download is worth nothing once what it
// came with is safe, or an empty string. file is relative to the download folder and
// begins with the entry of the download. Only a name that leaves no doubt counts, never
// that something is small or unknown.
func Remainder(file string, size int64) string {
	dirs := strings.Split(file, "/")
	name := dirs[len(dirs)-1]
	dirs = dirs[:len(dirs)-1]
	if len(dirs) == 0 || size < 0 {
		return "" // a single file is the download itself
	}
	below := dirs[1:]
	ext := Extension(name)
	stem := strings.TrimSuffix(name, path.Ext(name))
	inside := func(names ...string) bool {
		return slices.ContainsFunc(below, func(d string) bool { return slices.Contains(names, strings.ToLower(d)) })
	}
	switch {
	case Archive(name) || Growing(name) || Subtitle(name):
		return ""
	case Video(name):
		if size > mostSample {
			return ""
		}
		if inside("sample", "samples") || extra(nil, stem) == domain.FileSample {
			return RestSample
		}
		return ""
	case ext == "par2" && size <= mostRepair:
		return RestRepair
	case small[ext] != "" && size <= mostPaper:
		return small[ext]
	case images[ext] && size <= mostPicture && (inside("proof", "screens", "screenshots") || proofs.MatchString(stem)):
		return RestProof
	}
	return ""
}

// LongestSample is how long a sample can be at most, in seconds.
const LongestSample = 5 * 60

// Beside reports whether a file lies next to a video or in a directory next to it that is
// only there for such files.
func Beside(file, video string) bool {
	dir, home := path.Dir(file), path.Dir(video)
	if dir == home {
		return true
	}
	return path.Dir(dir) == home && slices.Contains([]string{"sample", "samples", "proof", "screens", "screenshots"}, strings.ToLower(path.Base(dir)))
}

// Named reports whether the directory of a video is named like the video or its title, so
// that it holds this download and no others.
func Named(video, title string) bool {
	dir := path.Base(path.Dir(video))
	for _, role := range []domain.FolderRole{domain.RoleMovies, domain.RoleSeries} {
		name, file := Parse(role, dir+".mkv").Title, Parse(role, path.Base(video)).Title
		if name != "" && (Same(name, title) || Same(name, file)) {
			return true
		}
	}
	return false
}

// Belongs reports whether a sidecar is meant for a video: its name is the same, with a
// language or a remark behind it at most.
func Belongs(sidecar, video string) bool {
	a, b := path.Base(sidecar), path.Base(video)
	a, b = strings.TrimSuffix(a, path.Ext(a)), strings.TrimSuffix(b, path.Ext(b))
	if len(a) < len(b) || !strings.EqualFold(a[:len(b)], b) {
		return false
	}
	rest := a[len(b):]
	return rest == "" || strings.ContainsAny(rest[:1], ". -_[(")
}
