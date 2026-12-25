//go:build unix

package collie

import (
	"errors"
	"os"
	"syscall"
)

var errNonRegularTranscript = errors.New("transcript path is not a regular file")

// openRegularFileNoBlock opens path with O_NONBLOCK so a FIFO (named pipe)
// without a writer never stalls before f.Stat confirms it is a regular file.
func openRegularFileNoBlock(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, errNonRegularTranscript
	}
	return f, fi, nil
}
