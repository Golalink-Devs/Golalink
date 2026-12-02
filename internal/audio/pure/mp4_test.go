package pure

import (
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"testing"
)

func TestMP4RejectsOversizedAACSample(t *testing.T) {
	m := mp4Audio{
		r:       strings.NewReader("sample"),
		sizes:   []uint32{0xffffffff},
		offsets: []int64{0},
	}
	if _, err := m.sample(); err == nil || !strings.Contains(err.Error(), "sample 0 is too large") {
		t.Fatalf("sample: %v, want an oversized sample error", err)
	}
}

func TestMP4ReadsFragmentsAsSamplesAreNeeded(t *testing.T) {
	const padding = "non-audio data"
	first := mp4TestFragment("first", padding)
	second := mp4TestFragment("second", "")
	r := bytes.NewReader(append(first, second...))
	m := mp4Audio{r: r, fragmentTrack: 1}
	if err := m.readFragment(); err != nil {
		t.Fatal(err)
	}
	if got, err := m.sample(); err != nil || string(got) != "first" {
		t.Fatalf("first sample = %q, error = %v", got, err)
	}
	if r.Len() != len(padding)+len(second) {
		t.Fatalf("remaining bytes = %d, want %d", r.Len(), len(padding)+len(second))
	}
	if got, err := m.sample(); err != nil || string(got) != "second" {
		t.Fatalf("second sample = %q, error = %v", got, err)
	}
	if _, err := m.sample(); err != io.EOF {
		t.Fatalf("after last sample: %v, want EOF", err)
	}
}

func mp4TestFragment(sample, padding string) []byte {
	box := func(kind string, body []byte) []byte {
		sized := binary.BigEndian.AppendUint32(nil, uint32(8+len(body)))
		return append(append(sized, kind...), body...)
	}
	tfhd := box("tfhd", []byte{0, 2, 0, 0, 0, 0, 0, 1})
	trun := []byte{0, 0, 2, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0}
	// The offset includes the enclosing moof, traf, trun and mdat headers.
	binary.BigEndian.PutUint32(trun[8:12], uint32(4*8+len(tfhd)+len(trun)))
	binary.BigEndian.PutUint32(trun[12:16], uint32(len(sample)))
	moof := box("moof", box("traf", append(tfhd, box("trun", trun)...)))
	return append(moof, box("mdat", []byte(sample+padding))...)
}
