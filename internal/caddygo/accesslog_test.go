package caddygo

import (
	"strings"
	"testing"
)

func TestAccessBatchResume(t *testing.T) {
	const row = `{"ts":1798633568.75,"request":{"method":"GET","host":"NAS.example.org:443","uri":"/photos?token=discard","client_ip":"192.0.2.1","headers":{"Referer":["https://news.example.org/private?q=discard"],"Authorization":["discard"]}},"size":123,"status":503,"bytes_read":42,"duration":0.25}` + "\n"
	key := [32]byte{1}
	initial := row + "bad\n" + row[:24]
	samples, cur, skipped, err := readAccessBatch(strings.NewReader(initial), logCursor{}, 8899, key)
	if err != nil || len(samples) != 1 || skipped != 1 || cur.Offset != int64(len(row)+4) {
		t.Fatal(cur, skipped, err)
	}
	s := samples[0]
	if s.Method != "GET" || s.Domain != "nas.example.org" || s.Port != 8899 || s.Path != "/photos" || s.Source != "news.example.org" || !s.HasVisitor || s.Status != 503 || s.Seconds != 0.25 || s.In != 42 || s.Out != 123 {
		t.Fatal(s)
	}
	data := initial + row[24:] + strings.Repeat("x", 1<<20) + "\n" + row
	samples, cur, _, err = readAccessBatch(strings.NewReader(data[cur.Offset:]), cur, 8899, key)
	if err != nil || len(samples) != 1 || samples[0] != s || !cur.Discard {
		t.Fatal(cur, err)
	}
	samples, cur, skipped, err = readAccessBatch(strings.NewReader(data[cur.Offset:]), cur, 8899, key)
	if err != nil || skipped != 1 || len(samples) != 1 || samples[0] != s || cur.Offset != int64(len(data)) {
		t.Fatal(cur, skipped, err)
	}
	rows, _, _, _ := readAccessBatch(strings.NewReader(strings.Repeat(row, 520)), logCursor{}, 8899, [32]byte{})
	if len(rows) != 512 || rows[0].HasVisitor {
		t.Fatal(len(rows))
	}
}
