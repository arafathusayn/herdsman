//go:build darwin && !cgo

package sys

func tree(pid int) (Sample, error) {
	return Sample{}, ErrUnsupported
}

func self() (Sample, error) {
	return Sample{}, ErrUnsupported
}
