//go:build !unix

package collie

import (
	"errors"
	"os"
)

var errNonRegularTranscript = errors.New("transcript path is not a regular file")

func openRegularFileNoBlock(path string) (*os.File, os.FileInfo, error) {
	f, err := os.Open(path)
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
