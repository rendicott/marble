package tools

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestComputerAXArgValidation(t *testing.T) {
	r := &Registry{}
	tc := &TurnContext{ReadPaths: map[string]bool{}}
	cases := []struct {
		args string
		want string
	}{
		{`{}`, "unknown action"},
		{`{"action":"hover"}`, "unknown action"},
		{`{"action":"state"}`, "pid is required"},
		{`{"action":"state","pid":12}`, "window_id is required"},
		{`{"action":"click","pid":12,"window_id":34}`, "element_token or x,y"},
		{`{"action":"click","pid":12,"window_id":34,"x":1}`, "element_token or x,y"},
		{`{"action":"state","pid":1.5,"window_id":1}`, "pid must be an integer"},
	}
	for _, c := range cases {
		_, err := r.computerAX(c.args, tc)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("args %s: got %v, want substring %q", c.args, err, c.want)
		}
	}
}

func TestComputerAXRequiresA11yCap(t *testing.T) {
	r := &Registry{}
	tc := &TurnContext{ReadPaths: map[string]bool{}}
	for _, args := range []string{
		`{"action":"list"}`,
		`{"action":"state","pid":1,"window_id":2}`,
		`{"action":"click","pid":1,"window_id":2,"element_token":"t1"}`,
	} {
		_, err := r.computerAX(args, tc)
		if err == nil || err.Error() != axCapMissing {
			t.Fatalf("args %s: got %v, want %q", args, err, axCapMissing)
		}
	}
}

func TestCapAXTree(t *testing.T) {
	short := "hello"
	if got, trunc := capAXTree(short); trunc || got != short {
		t.Fatalf("short tree: %q trunc=%v", got, trunc)
	}
	long := strings.Repeat("α", axTreeCap+10)
	got, trunc := capAXTree(long)
	if !trunc {
		t.Fatal("expected truncation")
	}
	if utf8.RuneCountInString(got) != axTreeCap {
		t.Fatalf("truncated rune count %d", utf8.RuneCountInString(got))
	}
}
