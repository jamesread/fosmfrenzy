package arduino

import (
	"strings"
	"testing"
)

// Lines captured from the real firmware on 2026-11-29.
func TestParseRealLines(t *testing.T) {
	l, err := Parse("H fosm 2 mega2560 6 57170 unknown 0*18\n")
	if err != nil || l.Kind != KindHello || l.Hello.Boot != 57170 || l.Hello.Buttons != 6 {
		t.Fatalf("hello: %+v %v", l, err)
	}
	l, err = Parse("S p 1 0 0 0 2000 600 1400 6 32 0 0 2764 5124 57170 0 0*35")
	if err != nil || l.Kind != KindStatus {
		t.Fatalf("status: %v", err)
	}
	st := l.Status
	if st.State != StatePlaying || st.Target != 6 || !st.Buttons[5].LED || st.Buttons[0].LED || st.Boot != 57170 {
		t.Errorf("status decoded wrong: %+v", st)
	}
	l, err = Parse("E 1 t 6 1425 0*24")
	if err != nil || l.Event.Type != EventTimeout || l.Event.Button != 6 || l.Event.TimeMs != 1425 {
		t.Errorf("event: %+v %v", l, err)
	}
	l, err = Parse("A 5 ok*70")
	if err != nil || !l.Ack.OK || l.Ack.ID != 5 {
		t.Errorf("ack: %+v %v", l, err)
	}
}

func TestCommandRoundTrip(t *testing.T) {
	b := string(Command("start 30000", 7))
	if b != "start 30000 #7*"+strings.ToUpper(hex2(Checksum("start 30000 #7")))+"\n" {
		t.Errorf("command = %q", b)
	}
	if string(Command("hello", 0)) != "hello*62\n" {
		t.Errorf("hello = %q", Command("hello", 0))
	}
}

func hex2(b byte) string {
	const d = "0123456789abcdef"
	return string([]byte{d[b>>4], d[b&15]})
}

func TestParseRejectsDamage(t *testing.T) {
	for _, s := range []string{
		"",
		"S p 1 0 0 0 2000 600 1400 6 32 0 0 2764 5124 57170 0 0",    // no checksum
		"S p 1 0 0 0 2000 600 1400 6 32 0 0 2764 5124 57171 0 0*35", // one digit changed
		"240 8839 44684 0 0*1C",                                     // tail of a line
		"S t 1 0 0 0 2000 0 0 0 62 0 1 3340hello*66 57170 18 0*09",  // merged lines
		"\x00\xffH fosm 2 mega2560 6 57170 unknown 0*18",            // junk in front
	} {
		if _, err := Parse(s); err == nil {
			t.Errorf("accepted damaged line %q", s)
		}
	}
}

func TestParseDiag(t *testing.T) {
	body := "D 5000 2 0 0 0 0 40 1 0 0 0 0 0"
	l, err := Parse(string(Command(body, 0)))
	if err != nil || l.Kind != KindDiag || l.Diag.Edges[5] != 40 || l.Diag.Presses[0] != 1 {
		t.Fatalf("diag: %+v %v", l, err)
	}
}
