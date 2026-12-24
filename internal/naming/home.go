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

// Below returns how many parts of the path of a file begin with the directory of its title.
func Below(kind, file string) int {
	return strings.Count(file, "/") + 2 - max(1, len(titleDirs(kind, file)))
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

// SaysOther reports whether the own name of a file is that of another title than the one its
// directory names. Releases often have short names of their own, so it also counts what the
// places say where it was before.
func SaysOther(file string, n domain.FileName, origins []string, names ...string) bool {
	if n.AltTitle == "" || calledLike(n.AltTitle, names) {
		return false
	}
	if n.MaybePart > 0 { // without the number it is the first reading that counts
		if title, _ := Title(strings.TrimSuffix(path.Base(file), path.Ext(file))); calledLike(title, names) {
			return false
		}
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
	case f.Match == domain.FileManual:
		return Elsewhere(f.Path, f.Settled, f.TitleKind, f.TMDBID, f.TitleYear, f.TitleName, f.TitleOriginal)
	case f.Match == domain.FileFound:
		return f.Unsure || SaysOther(f.Path, f.Name, f.Origins, f.TitleName, f.TitleOriginal)
	}
	return false
}
