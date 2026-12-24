//go:build !unix

package fileops

import (
	"errors"
	"os"

	"github.com/daknoblo/MediaManager/internal/disk"
)

func classify(err error) error {
	if err == nil {
		return nil
	}
	return errors.Join(errUnsupported, err)
}

func fstat(*os.File) (facts, error)                 { return facts{}, errUnsupported }
func setTime(*os.File, int64) error                 { return errUnsupported }
func forget(*os.File)                               {}
func (d *drive) rootThere() error                   { return disk.ErrRoot }
func (d *drive) lstat(string) (facts, error)        { return facts{}, errUnsupported }
func (d *drive) openFile(string) (*os.File, error)  { return nil, errUnsupported }
func (d *drive) readNames(string) ([]string, error) { return nil, errUnsupported }
func (d *drive) mkdir(string) error                 { return errUnsupported }
func (d *drive) create(string, uint32) (*os.File, error) {
	return nil, errUnsupported
}
func (d *drive) rename(string, string) error             { return errUnsupported }
func (d *drive) renameRandom(string, string) error       { return errUnsupported }
func (d *drive) hardlink(string, string) error           { return errUnsupported }
func (d *drive) occupy(string, string) (bool, error)     { return false, errUnsupported }
func (d *drive) peek(string) (string, error)             { return "", errUnsupported }
func (d *drive) renameOver(string, string, string) error { return errUnsupported }
func (d *drive) unlink(string) error                     { return errUnsupported }
func (d *drive) rmdir(string) error                      { return errUnsupported }
func (d *drive) syncDir(string) error                    { return errUnsupported }
func (d *drive) mountedReadOnly() (bool, error)          { return true, nil }
