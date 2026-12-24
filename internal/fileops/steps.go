package fileops

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
)

// Names that only exist while something is going on. They are random, so nobody else
// uses them, and start with a dot, so that nobody takes them for media.
const (
	ownPrefix    = ".mm-"
	restoredMark = " [restored "
)

// Own reports whether a name belongs to a change that is going on.
func Own(name string) bool { return strings.HasPrefix(name, ownPrefix) }

// Phases of a step. Each is stored before what it names begins. After a crash or an
// answer that got lost, the step goes on from its phase and from what the drive shows,
// never from what should have happened.
const (
	phaseRename = "rename" // the source is getting its new name
	phaseLink   = "link"   // the source is getting a second name
	phaseCopy   = "copy"   // a copy grows under a name of its own
	phaseCopied = "copied" // the copy is complete and compared, and gets its name
	phasePlaced = "placed" // the target is complete, the source goes
	phaseAside  = "aside"  // the file that is deleted gets a name of its own
	phaseErase  = "erase"  // under that name it was compared once more and goes
	phaseReturn = "return" // it stays after all and gets its name back
)

// stop ends a step without success. Nothing was lost.
type stop string

func (s stop) Error() string { return string(s) }

// unclear ends a step because nobody can tell where the file is.
type unclear struct{ why string }

func (u unclear) Error() string { return u.why }

// wait interrupts a step until the drive answers again.
type wait struct{ err error }

func (w wait) Error() string { return w.err.Error() }
func (w wait) Unwrap() error { return w.err }

// problemOf translates an error of the drive. Those that say more about the connection
// than about the file interrupt the step.
func problemOf(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, disk.ErrMissing):
		return stop(domain.StopGone)
	case errors.Is(err, errExists), errors.Is(err, errNotEmpty):
		return stop(domain.StopExists)
	case errors.Is(err, errUnsupported), errors.Is(err, errCross):
		return stop(domain.StopUnsupported)
	case errors.Is(err, errReadOnly):
		return stop(domain.StopReadOnly)
	case errors.Is(err, errFull):
		return stop(domain.StopFull)
	case errors.Is(err, errName):
		return stop(domain.StopName)
	case errors.Is(err, disk.ErrDenied):
		return stop(domain.StopDenied)
	case errors.Is(err, errInUse):
		return stop(domain.StopInUse)
	case errors.Is(err, disk.ErrLink), errors.Is(err, disk.ErrPath):
		return stop(domain.StopPlace)
	case errors.Is(err, errChangedMeanwhile):
		return stop(domain.StopChanged)
	default:
		return wait{err}
	}
}

// state is what a place looks like compared with what is expected there.
type state int

const (
	absent state = iota
	match
	other
)

// runner carries out one step.
type runner struct {
	d    *drive
	save func(context.Context, *domain.Step) error
	// settle is how long the system may still remember what a directory looked like
	// before an answer got lost.
	settle time.Duration
	// fresh is set until the first attempt to rename, compared once the copy was read
	// again by this very run.
	fresh, compared bool
}

func (r *runner) phase(ctx context.Context, s *domain.Step, name string) error {
	s.Phase = name
	return r.save(ctx, s)
}

// at compares a place with a stamp. With loose set the time does not matter.
func (r *runner) at(ctx context.Context, place string, want domain.Stamp, loose bool) (state, facts, error) {
	f, print, err := r.d.printed(ctx, place)
	switch {
	case err != nil:
		return other, f, err
	case !f.exists:
		return absent, f, nil
	case f.regular && f.size == want.Size && (loose || f.modTime == want.ModTime) && print == want.Print:
		return match, f, nil
	default:
		return other, f, nil
	}
}

// lost waits a moment after an answer got lost, until the system asks the drive again.
func (r *runner) lost(ctx context.Context, err error) error {
	if !disk.Transient(err) && !errors.Is(err, disk.ErrMissing) {
		return nil
	}
	return r.pause(ctx)
}

func (r *runner) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(r.settle):
		return nil
	}
}

const rounds = 6

// move brings a file to its target. Whatever interrupts it, the content exists under
// the old name, the new name or a name of its own, and never only partly under the new.
func (r *runner) move(ctx context.Context, s *domain.Step, folder string) error {
	r.fresh = s.Phase == ""
	if s.Phase == "" {
		at, _, err := r.at(ctx, s.Source, s.Stamp, false)
		switch {
		case err != nil:
			return problemOf(err)
		case at == absent:
			return stop(domain.StopGone)
		case at == other:
			return stop(domain.StopChanged)
		}
		dir, name := split(s.Target)
		dir, err = r.d.provide(ctx, folder, dir)
		if err != nil {
			return problemOf(err)
		}
		s.Target = dir + "/" + name // with the spelling of directories that are there
		if err := r.free(ctx, s.Target); err != nil {
			return err
		}
		if err := r.phase(ctx, s, phaseRename); err != nil {
			return err
		}
	}
	for range rounds {
		var again bool
		var err error
		switch s.Phase {
		case phaseRename:
			again, err = r.rename(ctx, s)
		case phaseLink:
			again, err = r.link(ctx, s)
		case phaseCopy:
			again, err = r.copy(ctx, s)
		case phaseCopied:
			again, err = r.place(ctx, s)
		case phasePlaced, phaseErase, phaseReturn:
			return r.clear(ctx, s)
		default:
			return unclear{domain.StopLost}
		}
		if err != nil || !again {
			return err
		}
	}
	return wait{disk.ErrIO}
}

// free makes sure that nothing at the target could be meant by its name.
func (r *runner) free(ctx context.Context, target string) error {
	dir, name := split(target)
	there, err := r.d.find(ctx, dir, name)
	switch {
	case err != nil:
		return problemOf(err)
	case there != "":
		return stop(domain.StopExists)
	}
	return nil
}

// both compares source and target with what is moved.
func (r *runner) both(ctx context.Context, s *domain.Step) (from, to state, err error) {
	if from, _, err = r.at(ctx, s.Source, s.Stamp, false); err != nil {
		return from, to, err
	}
	to, _, err = r.at(ctx, s.Target, s.Stamp, false)
	return from, to, err
}

// rename is the usual way: one request, and the server does it or not.
func (r *runner) rename(ctx context.Context, s *domain.Step) (again bool, err error) {
	from, to, err := r.both(ctx, s)
	if err != nil {
		return false, problemOf(err)
	}
	switch {
	case from != match && to == match:
		return false, nil // done, whatever is at the old place now is something else
	case from == match && to == absent:
	case from == match || (from == other && to == other):
		return false, stop(domain.StopExists)
	case from == other:
		return false, stop(domain.StopChanged)
	case to == other:
		// It was moved and changed afterwards, or somebody else took both.
		return false, unclear{domain.StopLost}
	default:
		if r.fresh {
			return false, stop(domain.StopGone)
		}
		return false, unclear{domain.StopLost}
	}
	r.fresh = false
	failed := r.d.move(ctx, s.Source, s.Target)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if failed == nil {
		dir, _ := split(s.Target)
		r.d.flush(ctx, dir)
		return r.check(ctx, s)
	}
	if err := r.lost(ctx, failed); err != nil {
		return false, err
	}
	from, to, err = r.both(ctx, s)
	switch {
	case err != nil:
		return false, problemOf(err)
	case from != match && to == match:
		return false, nil // the answer was wrong or got lost
	case from != match || to != absent:
		return true, nil // look again from the beginning
	case errors.Is(failed, errCross):
		return true, r.phase(ctx, s, phaseCopy)
	case errors.Is(failed, errUnsupported):
		return true, r.phase(ctx, s, phaseLink)
	}
	return false, problemOf(failed)
}

// check looks at the target after the drive said that it was moved. If the file is not
// the one that was looked at before, another program still works on it, and it goes back.
func (r *runner) check(ctx context.Context, s *domain.Step) (again bool, err error) {
	to, _, err := r.at(ctx, s.Target, s.Stamp, false)
	switch {
	case err != nil:
		return false, problemOf(err)
	case to == match:
		return false, nil
	case to == absent:
		return true, r.lost(ctx, disk.ErrMissing)
	}
	if err := r.d.move(ctx, s.Target, s.Source); err != nil {
		return false, unclear{domain.StopChanged}
	}
	return false, stop(domain.StopChanged)
}

// link gives the file its new name before the old one goes, on drives that cannot rename
// without the risk of overwriting.
func (r *runner) link(ctx context.Context, s *domain.Step) (again bool, err error) {
	from, to, err := r.both(ctx, s)
	if err != nil {
		return false, problemOf(err)
	}
	switch {
	case to == match && from != match:
		return false, nil
	case to == match:
		// Only if both have the same content one of them may go.
		_, a, err := r.d.checksum(ctx, s.Source)
		if err != nil {
			return false, problemOf(err)
		}
		_, b, err := r.d.checksum(ctx, s.Target)
		if err != nil {
			return false, problemOf(err)
		}
		if a != b {
			return false, stop(domain.StopExists)
		}
		s.Checksum = b
		return true, r.phase(ctx, s, phasePlaced)
	case to == other:
		if from == absent {
			return false, unclear{domain.StopLost}
		}
		return false, stop(domain.StopExists)
	case from == other:
		return false, stop(domain.StopChanged)
	case from == absent:
		return false, unclear{domain.StopLost}
	}
	failed := r.d.link(ctx, s.Source, s.Target)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if failed != nil {
		if err := r.lost(ctx, failed); err != nil {
			return false, err
		}
		if to, _, err := r.at(ctx, s.Target, s.Stamp, false); err != nil {
			return false, problemOf(err)
		} else if to == absent {
			if errors.Is(failed, errCross) {
				return true, r.phase(ctx, s, phaseCopy)
			}
			return false, problemOf(failed)
		}
	}
	return true, nil
}

// copy is only for a target on another drive.
func (r *runner) copy(ctx context.Context, s *domain.Step) (again bool, err error) {
	// What an earlier attempt left has a name only this step uses.
	if err := r.drop(ctx, s.Partial); err != nil {
		return false, err
	}
	from, f, err := r.at(ctx, s.Source, s.Stamp, false)
	switch {
	case err != nil:
		return false, problemOf(err)
	case from == absent:
		return false, stop(domain.StopGone)
	case from == other:
		return false, stop(domain.StopChanged)
	}
	if err := r.free(ctx, s.Target); err != nil {
		return false, err
	}
	sum, err := r.d.copy(ctx, s.Source, s.Partial, f)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if dropErr := r.drop(ctx, s.Partial); dropErr != nil {
			return false, dropErr
		}
		return false, problemOf(err)
	}
	written, back, err := r.d.checksum(ctx, s.Partial)
	if err != nil {
		return false, problemOf(err)
	}
	if written.size != s.Stamp.Size || back != sum {
		if err := r.drop(ctx, s.Partial); err != nil {
			return false, err
		}
		return false, stop(domain.StopMismatch)
	}
	s.Checksum, r.compared = sum, true
	return true, r.phase(ctx, s, phaseCopied)
}

// drop removes an incomplete copy.
func (r *runner) drop(ctx context.Context, partial string) error {
	if _, name := split(partial); !Own(name) {
		return unclear{domain.StopLost}
	}
	for range rounds {
		f, err := r.d.look(ctx, partial)
		if err != nil {
			return problemOf(err)
		}
		if !f.exists {
			return nil
		}
		if err := r.d.remove(ctx, partial); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := r.lost(ctx, err); err != nil {
				return err
			}
			if !disk.Transient(err) && !errors.Is(err, disk.ErrMissing) {
				return problemOf(err)
			}
		}
	}
	return wait{disk.ErrIO}
}

// complete reports whether a place holds the whole content.
func (r *runner) complete(ctx context.Context, at string, s *domain.Step) (state, error) {
	f, sum, err := r.d.checksum(ctx, at)
	switch {
	case err != nil:
		return other, err
	case !f.exists:
		return absent, nil
	case f.size == s.Stamp.Size && sum == s.Checksum && sum != "":
		return match, nil
	default:
		return other, nil
	}
}

// place gives the complete copy its name.
func (r *runner) place(ctx context.Context, s *domain.Step) (again bool, err error) {
	target, err := r.d.look(ctx, s.Target)
	if err != nil {
		return false, problemOf(err)
	}
	copied, err := r.d.look(ctx, s.Partial)
	if err != nil {
		return false, problemOf(err)
	}
	if target.exists {
		to, err := r.complete(ctx, s.Target, s)
		if err != nil {
			return false, problemOf(err)
		}
		if to == match {
			if err := r.drop(ctx, s.Partial); err != nil {
				return false, err
			}
			return true, r.phase(ctx, s, phasePlaced)
		}
		if to == other {
			if err := r.drop(ctx, s.Partial); err != nil {
				return false, err
			}
			return false, stop(domain.StopExists)
		}
		return true, nil
	}
	if copied.exists && !r.compared {
		if at, err := r.complete(ctx, s.Partial, s); err != nil {
			return false, problemOf(err)
		} else if at != match {
			copied.exists = false
		}
	}
	if !copied.exists {
		return true, r.phase(ctx, s, phaseCopy) // the original is still there
	}
	failed := r.d.move(ctx, s.Partial, s.Target)
	if errors.Is(failed, errUnsupported) {
		failed = r.d.link(ctx, s.Partial, s.Target)
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if failed != nil {
		if err := r.lost(ctx, failed); err != nil {
			return false, err
		}
		if f, err := r.d.look(ctx, s.Target); err != nil {
			return false, problemOf(err)
		} else if !f.exists {
			if err := r.drop(ctx, s.Partial); err != nil {
				return false, err
			}
			return false, problemOf(failed)
		}
	}
	dir, _ := split(s.Target)
	r.d.flush(ctx, dir)
	return true, nil
}

// clear removes the original after the target was compared with it once more.
func (r *runner) clear(ctx context.Context, s *domain.Step) error {
	at, err := r.complete(ctx, s.Target, s)
	if err != nil {
		return problemOf(err)
	}
	_, print, err := r.d.printed(ctx, s.Target)
	if err != nil {
		return problemOf(err)
	}
	want := domain.Stamp{Size: s.Stamp.Size, Print: print}
	err = r.end(ctx, s, func() (bool, error) {
		if at != match {
			return false, nil
		}
		now, _, err := r.at(ctx, s.Target, want, true)
		return now == match, err
	})
	if err == nil && at != match {
		return unclear{domain.StopLost}
	}
	return err
}

// delete removes a file for good. First it gets a name nobody else knows, then it is
// compared once more: what is deleted is exactly what was looked at, even if another
// program puts something new in its place at this moment.
func (r *runner) delete(ctx context.Context, s *domain.Step) error {
	if s.Phase == "" {
		at, _, err := r.at(ctx, s.Source, s.Stamp, false)
		switch {
		case err != nil:
			return problemOf(err)
		case at == absent:
			return stop(domain.StopGone)
		case at == other:
			return stop(domain.StopChanged)
		}
		if err := r.phase(ctx, s, phaseAside); err != nil {
			return err
		}
	}
	return r.end(ctx, s, func() (bool, error) { return r.survives(ctx, s) })
}

// survives reports whether one of the files that must stay is there. A step without any
// needs none.
func (r *runner) survives(ctx context.Context, s *domain.Step) (bool, error) {
	if len(s.Survivors) == 0 {
		return true, nil
	}
	var failed error
	for _, v := range s.Survivors {
		at, _, err := r.at(ctx, v.Path, v.Stamp, v.Moved)
		if err == nil && at == match {
			return true, nil
		}
		failed = errors.Join(failed, err)
	}
	return false, failed
}

// refused is why the source stays if what it depends on is not there.
func refused(s *domain.Step) string {
	if s.Kind == domain.StepMove {
		return domain.StopMismatch
	}
	return domain.StopLast
}

// end lets the source of a step disappear while allowed says that it may.
func (r *runner) end(ctx context.Context, s *domain.Step, allowed func() (bool, error)) error {
	if _, name := split(s.Aside); !Own(name) {
		return unclear{domain.StopLost}
	}
	if s.Phase == phaseReturn {
		return r.restore(ctx, s, s.Problem)
	}
	may := func() (bool, error) {
		ok, err := allowed()
		var w wait
		if err != nil && errors.As(problemOf(err), &w) {
			return false, w
		}
		return ok && err == nil, nil
	}
	for range rounds {
		hidden, _, err := r.at(ctx, s.Aside, s.Stamp, false)
		if err != nil {
			return problemOf(err)
		}
		if hidden == absent {
			at, _, err := r.at(ctx, s.Source, s.Stamp, false)
			switch {
			case err != nil:
				return problemOf(err)
			case at != match && (s.Kind == domain.StepMove || s.Phase == phaseErase):
				return nil // it is gone; what took its place in the meantime stays
			case at == absent:
				return stop(domain.StopGone)
			case at == other:
				return stop(domain.StopChanged)
			}
			if ok, err := may(); err != nil {
				return err
			} else if !ok {
				return stop(refused(s))
			}
			if err := r.d.hide(ctx, s.Source, s.Aside); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := r.lost(ctx, err); err != nil {
					return err
				}
				if f, lookErr := r.d.look(ctx, s.Aside); lookErr != nil {
					return problemOf(lookErr)
				} else if !f.exists && !errors.Is(err, disk.ErrMissing) {
					return problemOf(err)
				}
			}
			continue
		}
		if hidden == other {
			return r.back(ctx, s, domain.StopChanged)
		}
		if s.Phase != phaseErase {
			if err := r.phase(ctx, s, phaseErase); err != nil {
				return err
			}
		}
		// The last look, with the file already out of everybody's sight. If two paths
		// lead to the same file, the one that has to stay is missing now.
		if ok, err := may(); err != nil {
			return err
		} else if !ok {
			return r.back(ctx, s, refused(s))
		}
		if err := r.d.remove(ctx, s.Aside); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := r.lost(ctx, err); err != nil {
				return err
			}
			f, lookErr := r.d.look(ctx, s.Aside)
			switch {
			case lookErr != nil:
				return problemOf(lookErr)
			case !f.exists:
				return nil
			case disk.Transient(err):
				continue
			}
			p := problemOf(err)
			var why stop
			if !errors.As(p, &why) {
				return p
			}
			return r.back(ctx, s, string(why))
		}
		return nil
	}
	return wait{disk.ErrIO}
}

// back decides that a file stays although it was about to go.
func (r *runner) back(ctx context.Context, s *domain.Step, why string) error {
	s.Problem = why
	if err := r.phase(ctx, s, phaseReturn); err != nil {
		return err
	}
	return r.restore(ctx, s, why)
}

// restore gives a file its name back. If that is taken by now, it gets one next to it
// that everybody can see.
func (r *runner) restore(ctx context.Context, s *domain.Step, why string) error {
	dir, name := split(s.Source)
	ext := path.Ext(name)
	_, token := split(s.Aside)
	token = strings.TrimSuffix(strings.TrimPrefix(token, ownPrefix), ".old")
	stem := strings.TrimSuffix(name, ext)
	if len(ext) > 100 { // no real extension, and there has to be room for the rest
		stem, ext = name, ""
	}
	for len(stem)+len(ext)+len(token)+len(restoredMark)+1 > 250 {
		short := []rune(stem)
		stem = string(short[:len(short)-1])
	}
	second := path.Join(dir, stem+restoredMark+token+"]"+ext)
	for range rounds {
		f, err := r.d.look(ctx, s.Aside)
		if err != nil {
			return problemOf(err)
		}
		if !f.exists {
			return stop(why)
		}
		err = r.d.move(ctx, s.Aside, s.Source)
		if errors.Is(err, errUnsupported) || errors.Is(err, errExists) {
			err = r.d.hide(ctx, s.Aside, second)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			continue
		}
		if err := r.lost(ctx, err); err != nil {
			return err
		}
		if !disk.Transient(err) && !errors.Is(err, disk.ErrMissing) {
			return unclear{why}
		}
	}
	return wait{disk.ErrIO}
}

// tidy removes a directory and those below it as far as they are empty. Directories
// with anything in them stay, whatever it is.
func (r *runner) tidy(ctx context.Context, at string, depth int) error {
	f, err := r.d.look(ctx, at)
	if err != nil {
		return problemOf(err)
	}
	if !f.dir || depth > 12 {
		return nil
	}
	names, err := r.d.list(ctx, at)
	if err != nil {
		return problemOf(err)
	}
	for _, name := range names {
		below := at + "/" + name
		if f, err := r.d.look(ctx, below); err != nil {
			return problemOf(err)
		} else if f.dir {
			if err := r.tidy(ctx, below, depth+1); err != nil {
				return err
			}
		}
	}
	if names, err = r.left(ctx, at); err != nil {
		return problemOf(err)
	}
	if len(names) > 0 {
		return nil
	}
	if err := r.d.tidy(ctx, at); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if disk.Transient(err) {
			return problemOf(err)
		}
	}
	return nil // an empty directory that stays does no harm
}

// left lists what is in a directory. Network drives keep a deleted file under another
// name until it is closed, which can take a moment.
func (r *runner) left(ctx context.Context, at string) ([]string, error) {
	for tries := 0; ; tries++ {
		names, err := r.d.list(ctx, at)
		if err != nil || len(names) == 0 || tries == 3 || slices.ContainsFunc(names, func(n string) bool { return !ghost(n) }) {
			return names, err
		}
		if err := r.pause(ctx); err != nil {
			return nil, err
		}
	}
}

func ghost(name string) bool {
	return strings.HasPrefix(name, ".__smb") || strings.HasPrefix(name, ".nfs")
}

// climb removes a directory of the library if it is empty, then the one above it, up to
// the folder. Others next to it stay, even if they are empty.
func (r *runner) climb(ctx context.Context, folder, at string) error {
	for inside(at, folder) {
		f, err := r.d.look(ctx, at)
		if err != nil {
			return problemOf(err)
		}
		if f.exists {
			names, err := r.left(ctx, at)
			if err != nil {
				return problemOf(err)
			}
			if !f.dir || len(names) > 0 {
				return nil
			}
			if err := r.d.tidy(ctx, at); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if disk.Transient(err) {
					return problemOf(err)
				}
				return nil
			}
		}
		at = path.Dir(at)
	}
	return nil
}
