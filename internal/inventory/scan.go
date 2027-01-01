package inventory

import (
	"context"
	"errors"
	"path"
	"strings"
	"sync"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/naming"
	"github.com/daknoblo/MediaManager/internal/probe"
	"github.com/daknoblo/MediaManager/internal/store"
	"github.com/daknoblo/MediaManager/internal/tasks"
)

const (
	saveBatch = 200
	// Two at once keep a drive far away busy without blocking everybody else on it.
	probeWorkers = 2
	// After that many failures in a row it is the connection, not the files.
	brokenAfter = 5
	// A scan that would lose more than half of at least that many files is not
	// believed.
	suspiciousLoss = 10
)

// scan reads a folder: which files there are, which titles they belong to and what
// they contain. Each step stores what it found, so an interrupted scan loses
// nothing and the next one only does what is left.
func (s *Service) scan(ctx context.Context, p scanPayload) error {
	if p.Folder == 0 {
		folders, err := s.store.Folders(ctx)
		if err != nil {
			return err
		}
		for _, f := range folders {
			if err := s.enqueue(ctx, f, p.Manual); err != nil {
				return err
			}
		}
		return nil
	}
	folder, err := s.store.Folder(ctx, p.Folder)
	if err != nil || folder == nil {
		return err // removed since the scan was planned
	}
	s.mu.Lock()
	s.progress = &Progress{Folder: *folder, Phase: PhaseList, Began: s.now(), Phased: s.now()}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.progress = nil
		clear(s.views) // they may be a moment old
		s.mu.Unlock()
	}()
	s.logFor(*folder).Info("media folder is being read", "folder", folder.ID)

	code, err := s.list(ctx, *folder)
	if err != nil {
		return err
	}
	if code == "" && s.read != nil {
		s.read(ctx, folder.ID)
	}
	if p.Manual {
		if err := s.store.RetryDoubtful(ctx, folder.ID); err != nil {
			return err
		}
	}
	// Titles come before the technical data: they take minutes, not hours.
	matchErr := s.match(ctx, *folder)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := s.publish(ctx); err != nil {
		return err
	}
	switch code {
	case domain.ProblemRoot, domain.ProblemMissing, domain.ProblemLink, domain.ProblemDenied:
		// Asking again soon would not help.
		return tasks.Permanent(scanError(*folder, code))
	case domain.ProblemTimeout, domain.ProblemIO:
		return scanError(*folder, code)
	}
	if err := s.examine(ctx, *folder); err != nil {
		return err
	}
	if matchErr != nil {
		return matchErr
	}
	s.logFor(*folder).Info("media folder read", "folder", folder.ID, "problem", code)
	return nil
}

// list compares the directories with what is stored. It returns why the result is
// incomplete, if it is. A file only counts as gone if its directory could be read,
// is not empty and does not mention it.
func (s *Service) list(ctx context.Context, folder domain.Folder) (string, error) {
	if err := s.store.BeginScan(ctx, folder.ID); err != nil {
		return "", err
	}
	known, err := s.store.KnownFiles(ctx, folder.ID)
	if err != nil {
		return "", err
	}
	present := 0
	for _, k := range known {
		if k.State != store.FileGone {
			present++
		}
	}
	s.report(func(p *Progress) { p.Total = present })

	seen := map[int64]bool{}
	found := 0
	doubtful := map[string]bool{} // directories and files nothing is known about
	emptied := map[string]*loss{} // directories with nothing in them
	var strays []store.Stray
	code, broken := "", 0
	var batch []store.SeenFile
	flush := func() error {
		err := s.store.SaveSeen(ctx, folder, naming.Version, batch)
		batch = batch[:0]
		return err
	}
	skip := func(name string) bool { return folder.Role == domain.RoleDownload && naming.Unfinished(name) }
	walkErr := s.disk.Walk(ctx, folder.Path, skip, func(l disk.Listing) error {
		dir := strings.TrimPrefix(strings.TrimPrefix(l.Path, folder.Path), "/")
		if l.Err == nil && l.Empty {
			emptied[dir] = &loss{places: map[string]bool{}}
		}
		if l.Err != nil {
			doubtful[dir] = true
			code = domain.ProblemPartial
			if broken++; broken >= brokenAfter && disk.Transient(l.Err) {
				return l.Err
			}
		} else {
			broken = 0
		}
		for _, name := range l.Doubtful {
			code = domain.ProblemPartial
			doubtful[path.Join(dir, name)] = true
		}
		for _, e := range l.Files {
			if _, ok := fileops.Stray(e.Name); ok && len(strays) < 1000 {
				strays = append(strays, store.Stray{Path: path.Join(folder.Path, dir, e.Name), Size: e.Size})
			}
			if !naming.Video(e.Name) || fileops.Own(e.Name) {
				continue
			}
			found++
			f := store.SeenFile{Path: path.Join(dir, e.Name), Size: e.Size, ModTime: e.ModTime.UnixNano()}
			k, ok := known[f.Path]
			if ok {
				f.ID, f.Changed = k.ID, k.Size != f.Size || k.ModTime != f.ModTime
				seen[k.ID] = true
			}
			if !ok || k.Parser != naming.Version {
				name := naming.Parse(folder.Role, f.Path)
				f.Name = &name
			}
			batch = append(batch, f)
			if len(batch) >= saveBatch {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		s.report(func(p *Progress) { p.Done = found; p.Total = max(p.Total, found) })
		return nil
	})
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err := flush(); err != nil {
		return "", err
	}
	if walkErr != nil {
		if !disk.Transient(walkErr) && !isDiskError(walkErr) {
			return "", walkErr // the database
		}
		code = problem(walkErr)
	}

	// Somebody who deletes a movie often leaves its directory behind. More files, or
	// several directories, that are gone from an empty one look like a drive that is
	// not mounted there, and the folder itself is never empty for that reason.
	for _, k := range known {
		if k.State == store.FileGone {
			continue
		}
		for at := parent(k.Path); at != ""; at = parent(at) {
			if l := emptied[at]; l != nil {
				l.files++
				l.places[parent(k.Path)] = true
			}
		}
	}
	for dir, l := range emptied {
		if dir == "" || l.files >= suspiciousLoss || len(l.places) > 1 {
			doubtful[dir] = true
		}
	}
	var gone, unsure []int64
	for _, k := range known {
		switch {
		case seen[k.ID] || k.State == store.FileGone:
		case walkErr != nil || uncertain(doubtful, k.Path):
			unsure = append(unsure, k.ID)
		default:
			gone = append(gone, k.ID)
		}
	}
	switch {
	case code != "":
	case found == 0 && present > 0:
		code = domain.ProblemEmpty
	case len(gone) >= suspiciousLoss && len(gone)*2 > present:
		code = domain.ProblemVanished
	}
	if code == domain.ProblemEmpty || code == domain.ProblemVanished {
		gone, unsure = nil, append(unsure, gone...)
	}
	if code == "" && len(unsure) > 0 {
		code = domain.ProblemPartial
	}
	if code == "" || len(strays) > 0 {
		if err := s.store.SetStrays(ctx, folder.ID, strays); err != nil {
			return "", err
		}
	}
	return code, s.store.ConcludeScan(ctx, folder.ID, gone, unsure, code)
}

// loss is what used to be somewhere below a directory that is empty now.
type loss struct {
	files  int
	places map[string]bool // directories the files were in
}

func isDiskError(err error) bool {
	for _, known := range []error{disk.ErrRoot, disk.ErrMissing, disk.ErrDenied, disk.ErrLink, disk.ErrPath} {
		if errors.Is(err, known) {
			return true
		}
	}
	return false
}

// parent returns the directory of a file, empty for the folder itself.
func parent(file string) string {
	if dir := path.Dir(file); dir != "." {
		return dir
	}
	return ""
}

// uncertain reports whether the file itself or a directory above it could not be
// read.
func uncertain(doubtful map[string]bool, file string) bool {
	for at := file; ; at = path.Dir(at) {
		if at == "." {
			return doubtful[""]
		}
		if doubtful[at] {
			return true
		}
	}
}

// examine reads the technical data of all files that lack it.
func (s *Service) examine(ctx context.Context, folder domain.Folder) error {
	files, err := s.store.Unexamined(ctx, folder.ID, probe.Version)
	if err != nil || len(files) == 0 {
		return err
	}
	if !s.probe.Available() {
		s.logFor(folder).Warn("files cannot be examined, ffprobe is missing or runs as root")
		return nil
	}
	s.phase(PhaseProbe, len(files))
	work := make(chan store.Unexamined)
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var wait sync.WaitGroup
	var mu sync.Mutex
	failures := 0
	for range probeWorkers {
		wait.Go(func() {
			for f := range work {
				transient, err := s.examineOne(ctx, folder, f)
				if err != nil {
					stop(err)
					continue
				}
				mu.Lock()
				if failures++; !transient {
					failures = 0
				}
				broken := failures >= brokenAfter
				mu.Unlock()
				if broken {
					stop(scanError(folder, domain.ProblemIO))
				}
				s.report(func(p *Progress) {
					p.Done++
					if transient {
						p.Failed++
					}
				})
			}
		})
	}
feed:
	for _, f := range files {
		select {
		case work <- f:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wait.Wait()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return nil
}

// examineOne reports whether the connection rather than the file is the problem.
// An error means that the scan cannot go on.
func (s *Service) examineOne(ctx context.Context, folder domain.Folder, f store.Unexamined) (transient bool, err error) {
	state, reason, tech := domain.ProbeOK, "", domain.Technical{}
	file, info, err := s.disk.Open(ctx, folder.Path+"/"+f.Path)
	if err == nil {
		if info.Size() != f.Size || info.ModTime().UnixNano() != f.ModTime {
			disk.Close(file)
			return false, nil // still being written, the next scan sees it
		}
		tech, err = s.probe.Probe(ctx, file)
		disk.Close(file)
	}
	switch {
	case ctx.Err() != nil:
		return false, context.Cause(ctx)
	case err == nil:
	case errors.Is(err, probe.ErrInvalid):
		state, reason = domain.ProbeFailed, "invalid"
		// A connection that broke while the file was read looks the same.
		if readErr := s.disk.Readable(ctx, folder.Path+"/"+f.Path); disk.Transient(readErr) {
			state, reason, transient = domain.ProbeRetry, problem(readErr), true
		}
	case errors.Is(err, probe.ErrNoVideo):
		state, reason = domain.ProbeFailed, "noVideo"
	case errors.Is(err, probe.ErrTool):
		return false, tasks.Permanent(err)
	case errors.Is(err, disk.ErrMissing):
		return false, nil
	case errors.Is(err, disk.ErrPath):
		state, reason = domain.ProbeFailed, "name"
	case errors.Is(err, disk.ErrDenied), errors.Is(err, disk.ErrLink):
		state, reason = domain.ProbeRetry, problem(err)
	default:
		state, reason, transient = domain.ProbeRetry, domain.ProblemTimeout, true
		if errors.Is(err, disk.ErrIO) {
			reason = domain.ProblemIO
		}
	}
	return transient, s.store.SaveTechnical(ctx, f, state, reason, probe.Version, tech)
}
