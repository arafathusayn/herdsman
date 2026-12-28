//go:build !darwin && !linux

package config

import (
	"errors"
	"os"
)

func tryLock(*os.File) (free bool, err error) { return false, errors.ErrUnsupported }
