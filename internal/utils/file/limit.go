package file

import (
	"fmt"
	"io"
)

// ArchiveStreamSlack is what a decompressed tar stream may hold beyond the files it
// is read for: headers, padding and the members that are skipped. Add it to the
// limit on the files' total size.
const ArchiveStreamSlack = 64 << 20

// limitedReader reads at most limit bytes and then fails, instead of ending the
// stream quietly the way io.LimitReader does.
type limitedReader struct {
	r     io.Reader
	limit int64
	left  int64
	what  string
}

// LimitedReader returns a reader over r that fails once more than n bytes can be
// read from it. what names the stream in the error ("the decompressed archive").
func LimitedReader(r io.Reader, n int64, what string) io.Reader {
	return &limitedReader{r: r, limit: n, left: n, what: what}
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.left <= 0 {
		// One more byte tells whether the stream ends exactly at the limit.
		var one [1]byte
		if n, err := l.r.Read(one[:]); n > 0 {
			return 0, fmt.Errorf("%s is larger than %d bytes", l.what, l.limit)
		} else {
			return 0, err
		}
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}
