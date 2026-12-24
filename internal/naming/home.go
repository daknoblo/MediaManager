package naming

import (
	"strconv"
	"strings"

	"github.com/daknoblo/MediaManager/internal/domain"
)

// titleDir returns the directories above a file without those of a season or a part: the
// place of the title it lies with, or nothing if it lies with others.
func titleDir(file string) string {
	parts := strings.Split(compose.Replace(file), "/")
	dirs := parts[:len(parts)-1]
	for len(dirs) > 0 {
		last := dirs[len(dirs)-1]
		if !specialsDir[strings.ToLower(strings.TrimSpace(last))] && !seasonDir.MatchString(last) && !partDirectory.MatchString(last) {
			break
		}
		dirs = dirs[:len(dirs)-1]
	}
	return strings.Join(dirs, "/")
}

// Elsewhere reports whether a file lies in a directory that is not named like its title,
// unless it lay there when somebody said which title it is. settled is that place, empty if
// nobody knows. Both are below the media folder.
func Elsewhere(file, settled string, id int64, year int, names ...string) bool {
	dir := titleDir(file)
	if dir == "" || (settled != "" && strings.EqualFold(dir, titleDir(settled))) {
		return false
	}
	dir = dir[strings.LastIndexByte(dir, '/')+1:]
	if m := tmdbTag.FindStringSubmatch(dir); m != nil {
		return m[1] != strconv.FormatInt(id, 10)
	}
	title, at := Title(beforeSeason(idTag.ReplaceAllString(dir, " ")))
	if at > 0 && year > 0 && !near(at, year) {
		return true
	}
	for _, name := range names {
		if Same(title, name) {
			return false
		}
	}
	return true
}

// Misplaced reports whether a person has said which title a file of the library is, and the
// file was put into the directory of another one since. The assignment may still be right,
// but nothing is deleted because of it: not this file, and no other one in its favour.
func Misplaced(f *domain.File) bool {
	return f.Match == domain.FileManual && f.Role.Library() && Elsewhere(f.Path, f.Settled, f.TMDBID, f.TitleYear, f.TitleName, f.TitleOriginal)
}
