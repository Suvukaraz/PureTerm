package session

import (
	"net/url"
	"strings"
	"testing"
)

func FuzzCWDScannerFragmentation(f *testing.F) {
	f.Add("hello world", uint16(1))
	f.Add("grüß", uint16(10))
	f.Fuzz(func(t *testing.T, name string, split uint16) {
		if len(name) > 200 || strings.ContainsRune(name, 0) {
			t.Skip()
		}
		p := "/tmp/" + url.PathEscape(name)
		data := []byte("\x1b]7;file://localhost" + p + "\x1b\\")
		n := int(split) % (len(data) + 1)
		var whole, fragmented cwdScanner
		want := whole.Scan(data)
		got := fragmented.Scan(data[:n])
		if second := fragmented.Scan(data[n:]); second != "" {
			got = second
		}
		if got != want {
			t.Fatalf("fragmentation changed result: %q != %q (split %d)", got, want, n)
		}
	})
}
