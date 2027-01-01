package naming

import (
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/media"
)

// titleDirs returns the directories above a file without those of a season or a part: the
// place of the title it lies with, or nothing if it lies with others. Movies have no seasons,
// so "Series 7" is the name of one.
func titleDirs(kind, file string) []string {
	parts := strings.Split(compose.Replace(file), "/")
	dirs := parts[:len(parts)-1]
	for len(dirs) > 0 {
		last := dirs[len(dirs)-1]
		season := kind == media.MediaSeries && len(dirs) > 1 && seasonDir.MatchString(last)
		if !season && !specialsDir[strings.ToLower(strings.TrimSpace(last))] && !partDirectory.MatchString(last) {
			break
		}
		dirs = dirs[:len(dirs)-1]
	}
	return dirs
}

// Place returns the directory of the title a file lies with, or nothing if it lies with others.
func Place(kind, file string) string {
	dirs := titleDirs(kind, file)
	if len(dirs) == 1 && kind == media.MediaSeries && seasonDir.MatchString(dirs[0]) {
		return "" // the season of whatever the media folder is
	}
	return strings.Join(dirs, "/")
}

// Below returns how many parts at the end of the path of a file have to be the same elsewhere
// to say that it is the same file: from the directory of its title on, or with the media
// folder if there is none.
func Below(kind, file string) int {
	parts := strings.Count(file, "/") + 1
	if at := Place(kind, file); at != "" {
		return parts - strings.Count(at, "/")
	}
	return parts + 1
}

// Elsewhere reports whether a file lies in a directory that is not clearly that of its title,
// unless it lay there when somebody said which title it is. settled is that place, empty if
// nobody knows. Both are below the media folder. Movies are made again under the same name,
// so a directory of one has to name the year as well.
func Elsewhere(file, settled, kind string, id int64, year int, names ...string) bool {
	dirs := titleDirs(kind, file)
	if len(dirs) == 0 || (settled != "" && strings.EqualFold(strings.Join(dirs, "/"), strings.Join(titleDirs(kind, settled), "/"))) {
		return false
	}
	dir := dirs[len(dirs)-1]
	if m := tmdbTag.FindStringSubmatch(dir); m != nil {
		return m[1] != strconv.FormatInt(id, 10)
	}
	dir = idTag.ReplaceAllString(dir, " ")
	if kind == media.MediaSeries {
		dir = beforeSeason(dir)
	}
	title, at := Title(dir)
	if (at > 0 && year > 0 && !near(at, year)) || (at == 0 && kind == media.MediaMovie) {
		return true
	}
	return !calledLike(title, names)
}

func calledLike(title string, names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return Same(title, name) })
}

// besideNumber returns the own title of a movie that only has a number of TMDB because its
// directory has one. The number counts for everything in there, also for what does not belong.
func besideNumber(file string) (string, int) {
	parts := strings.Split(compose.Replace(file), "/")
	last := len(parts) - 1
	stem := strings.TrimSuffix(parts[last], path.Ext(parts[last]))
	if tmdbTag.MatchString(stem) {
		return "", 0
	}
	title, year := Title(partDisc.ReplaceAllString(idTag.ReplaceAllString(stem, " "), " "))
	if title == "" || generic.MatchString(strings.ToLower(title)) {
		return "", 0
	}
	for _, dir := range slices.Backward(parts[:last]) {
		if tmdbTag.MatchString(dir) {
			if above, _ := Title(idTag.ReplaceAllString(dir, " ")); Same(above, title) {
				return "", 0
			}
			return title, year
		}
	}
	return "", 0
}

// SaysOther reports whether the own name of a file is that of another title than the one its
// directory names. Releases often have short names of their own, so it also counts what the
// places say where it was before.
func SaysOther(file string, n domain.FileName, origins []string, names ...string) bool {
	own, year := n.AltTitle, n.AltYear
	if n.MaybePart > 0 {
		// "Example Part 2" is not "Example", even if both can be read from the name.
		own, year = Title(strings.TrimSuffix(path.Base(file), path.Ext(file)))
	}
	if own == "" && n.Kind == domain.FileMovie {
		own, year = besideNumber(file)
	}
	if own == "" || calledLike(own, names) {
		return false
	}
	if year > 0 {
		return true // no short name has a year: a download can hold two movies
	}
	for _, at := range origins {
		for _, part := range strings.Split(strings.TrimSuffix(at, path.Ext(at)), "/") {
			if title, _ := Title(beforeSeason(idTag.ReplaceAllString(part, " "))); calledLike(title, names) {
				return false
			}
		}
	}
	return true
}

// Misplaced reports whether it is uncertain that a file of the library is the title it is
// assigned to. A person has said so, but it was put into another directory since. Or nobody
// has, and its own name is that of another title, or there are several of this name. The
// assignment may still be right, but nothing is deleted because of it: not this file, and no
// other one in its favour.
func Misplaced(f *domain.File) bool {
	switch {
	case !f.Role.Library():
		return false
	case f.Match == domain.FileManual: // uncertain if its title was connected with TMDB later
		return f.Unsure || Elsewhere(f.Path, f.Settled, f.TitleKind, f.TMDBID, f.TitleYear, f.TitleName, f.TitleOriginal)
	case media.Own(f.TMDBID):
		return false // it lies with the others a person has named
	case f.Match == domain.FileFound:
		return f.Unsure || SaysOther(f.Path, f.Name, f.Origins, f.TitleName, f.TitleOriginal)
	}
	return false
}
