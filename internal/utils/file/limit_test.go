package file

import (
	"io"
	"strings"
	"testing"
)

func TestLimitedReader(t *testing.T) {
	t.Parallel()
	got, err := io.ReadAll(LimitedReader(strings.NewReader("12345"), 5, "the stream"))
	if err != nil || string(got) != "12345" {
		t.Fatalf("a stream of exactly the limit: %q, %v", got, err)
	}
	_, err = io.ReadAll(LimitedReader(strings.NewReader("123456"), 5, "the stream"))
	if err == nil || !strings.Contains(err.Error(), "the stream is larger than 5 bytes") {
		t.Fatalf("err = %v, want the limit error", err)
	}
}
