//go:build !linux && !darwin && !freebsd

package application

import "os"

func writable(dir string) error {
	_, err := os.Stat(dir)
	return err
}
