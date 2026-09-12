package filex

import (
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

func FileOrDirExists(filename string) bool {
	_, err := os.Stat(filename)
	return !os.IsNotExist(err)
}

// EmbedPath builds a path inside the embedded FS. embed.FS keys always use
// forward slashes, so path.Join (not filepath.Join) must be used to stay
// correct on Windows, where filepath.Join would emit backslashes.
func EmbedPath(elem ...string) string {
	return path.Join(elem...)
}

func ReadFileFromEmbed(src string) ([]byte, error) {
	return embedDir.ReadFile(src)
}

func ReadDirFromEmbed(src string) ([]fs.DirEntry, error) {
	return fs.ReadDir(embedDir, src)
}

func CopyFileFromEmbed(src, dst string) error {
	var (
		err   error
		srcfd fs.File
		dstfd *os.File
	)

	if srcfd, err = embedDir.Open(src); err != nil {
		return err
	}
	defer srcfd.Close()

	if dstfd, err = os.OpenFile(dst, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0766); err != nil {
		return err
	}
	defer dstfd.Close()

	if _, err = io.Copy(dstfd, srcfd); err != nil {
		return err
	}
	return nil
}

func CopyDirFromEmbed(src, dst string) error {
	var (
		err error
		fds []fs.DirEntry
	)

	if err = os.MkdirAll(dst, 0766); err != nil {
		return err
	}
	if fds, err = embedDir.ReadDir(src); err != nil {
		return err
	}
	for _, fd := range fds {
		srcfp := EmbedPath(src, fd.Name())
		dstfp := filepath.Join(dst, fd.Name())

		if fd.IsDir() {
			if err = CopyDirFromEmbed(srcfp, dstfp); err != nil {
				return err
			}
		} else {
			if err = CopyFileFromEmbed(srcfp, dstfp); err != nil {
				return err
			}
		}
	}
	return nil
}

func FileURL(filepath string) string {
	return "file://" + filepath
}
