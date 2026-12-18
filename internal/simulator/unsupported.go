//go:build !darwin || !cgo

package simulator

import "errors"

func (Device) native(Request) error {
	return errors.New("sim requires a macOS build with cgo")
}
