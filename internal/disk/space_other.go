//go:build !linux && !darwin

package disk

import (
	"errors"
	"os"
)

func spaceOf(*os.File) (Space, error) { return Space{}, errors.ErrUnsupported }
