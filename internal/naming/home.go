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

// discDirs are directories of a disc. They name no title.
var discDirs = words(`video_ts audio_ts bdmv stream certificate backup playlist clipinf`)

// numbers returns the number of TMDB in the own name of a file and the one of the innermost
// directory that has one, with the position of that directory.
func numbers(parts []string) (own, above int64, at int) {
	last := len(parts) - 1
	if m := tmdbTag.FindStringSubmatch(parts[last]); m != nil {
		own, _ = strconv.ParseInt(m[1], 10, 64)
	}
	for i, dir := range slices.Backward(parts[:last]) {
		if m := tmdbTag.FindStringSubmatch(dir); m != nil {
			above, _ = strconv.ParseInt(m[1], 10, 64)
			return own, above, i
		}
	}
	return own, 0, -1
}

// Numbers returns the number of TMDB in the own name of a file, and the one of its directory.
func Numbers(file string) (own, above int64) {
	own, above, _ = numbers(strings.Split(file, "/"))
	return own, above
}

// besideNumber returns what a file says that it is, if it only has a number of TMDB because a
// directory has one. The number counts for everything in there, also for what does not belong:
// a file with another name, or a directory of another title, such as that of a spin-off.
func besideNumber(file string, kind domain.FileKind, names []string) (string, int) {
	parts := strings.Split(compose.Replace(file), "/")
	own, _, at := numbers(parts)
	if own > 0 || at < 0 {
		return "", 0
	}
	above, _ := Title(beforeSeason(idTag.ReplaceAllString(parts[at], " ")))
	meant := func(title string) bool { return Same(title, above) || calledLike(title, names) }
	last := len(parts) - 1
	if kind == domain.FileMovie {
		stem := strings.TrimSuffix(parts[last], path.Ext(parts[last]))
		title, year := Title(partDisc.ReplaceAllString(idTag.ReplaceAllString(stem, " "), " "))
		if title != "" && !generic.MatchString(strings.ToLower(title)) {
			if meant(title) {
				return "", 0
			}
			return title, year
		}
	}
	for _, dir := range slices.Backward(parts[at+1 : last]) {
		name := strings.ToLower(strings.TrimSpace(dir))
		_, season := Season(dir)
		_, clips := extraDirs[name]
		title, year := Title(beforeSeason(idTag.ReplaceAllString(dir, " ")))
		if title == "" || generic.MatchString(strings.ToLower(title)) || meant(title) || (season && seasonDir.MatchString(dir)) || specialsDir[name] || partDirectory.MatchString(dir) || discDirs[name] || bonusDirs[name] || clips {
			continue
		}
		return title, year
	}
	return "", 0
}

// Supports reports whether the first place a file had says that it is a title: its name or the
// directories it was in, the innermost first. As soon as one is called like the title or has its
// number of TMDB, it does, and as soon as one is called like anything else, it does not. That can
// only be a short name of the release, but nobody can tell.
func Supports(role domain.FolderRole, first string, id int64, names ...string) bool {
	parts := strings.Split(compose.Replace(strings.TrimSuffix(first, path.Ext(first))), "/")
	last := len(parts) - 1
	for i, part := range slices.Backward(parts) {
		title := ""
		if i == last {
			title = Parse(role, path.Base(first)).Title
		} else if name := strings.ToLower(strings.TrimSpace(part)); !specialsDir[name] && !partDirectory.MatchString(part) && !discDirs[name] && !seasonDir.MatchString(part) {
			title, _ = Title(beforeSeason(idTag.ReplaceAllString(part, " ")))
		}
		switch m := tmdbTag.FindStringSubmatch(part); {
		case m != nil:
			return m[1] == strconv.FormatInt(id, 10) && (title == "" || generic.MatchString(strings.ToLower(title)) || calledLike(title, names))
		case calledLike(title, names):
			return true
		case title != "" && !generic.MatchString(strings.ToLower(title)):
			return false
		}
	}
	return false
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
	if own == "" && n.Kind.Main() {
		own, year = besideNumber(file, n.Kind, names)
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
		return f.Unsure || Several(f.Path) || SaysOther(f.Path, f.Name, f.Origins, f.TitleName, f.TitleOriginal)
	}
	return false
}

// Differ reports whether some files that count as the same title are called differently: one like
// the title, or a person has said so, and another one like something else, or two of them like
// different things. If all have the same other name, it is a translation nobody here knows. One
// beside the known name cannot be told from a sequel or a spin-off, so a person has to.
func Differ(files []*domain.File) bool {
	like, other := false, ""
	for _, f := range files {
		switch name := Otherwise(f); {
		case name == "":
			like = like || f.Match == domain.FileManual || calledLike(f.Name.Title, []string{f.TitleName, f.TitleOriginal}) || calledLike(f.Name.AltTitle, []string{f.TitleName, f.TitleOriginal})
		case other != "" && !Same(name, other):
			return true
		default:
			other = name
		}
	}
	return like && other != ""
}

// Otherwise returns the title a file is called like, if it is another one than the one it was
// assigned to without a person.
func Otherwise(f *domain.File) string {
	names := []string{f.TitleName, f.TitleOriginal}
	if f.Match == domain.FileManual || media.Own(f.TMDBID) || !f.Name.Kind.Main() || calledLike(f.Name.Title, names) || calledLike(f.Name.AltTitle, names) ||
		(len(f.Origins) > 0 && Supports(f.Role, f.Origins[0], f.TMDBID, names...)) {
		return ""
	}
	return f.Name.Title
}
