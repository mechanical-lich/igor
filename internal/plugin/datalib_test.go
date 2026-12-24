package plugin

import (
	"reflect"
	"testing"
)

func TestCSVParse(t *testing.T) {
	text := "\uFEFFid, name ,note,flag\r\n" +
		"1,\"Otter, Brave\",\"two\nlines\",true\r\n" +
		"\r\n" +
		"2,short\r\n" +
		"3,x,y,false,extra\r\n"

	got, err := csvParse(text)
	if err != nil {
		t.Fatal(err)
	}
	want := []any{
		map[string]any{"id": "1", "name": "Otter, Brave", "note": "two\nlines", "flag": "true"},
		map[string]any{"id": "2", "name": "short", "note": "", "flag": ""},
		map[string]any{"id": "3", "name": "x", "note": "y", "flag": "false"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
}

func TestCSVParseEdgeCases(t *testing.T) {
	if got, err := csvParse(""); err != nil || len(got.([]any)) != 0 {
		t.Errorf("empty text: %v, %v", got, err)
	}

	got, err := csvParse("a;;a\n1;2;3", ";")
	want := []any{map[string]any{"a": "1", "column_2": "2", "column_3": "3"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("delimiter and blank or repeated headers: %#v, %v", got, err)
	}

	for _, bad := range [][]any{{}, {42}, {"a,b", ",,"}, {"a,b", 1}} {
		if _, err := csvParse(bad...); err == nil {
			t.Errorf("csvParse(%v) should fail", bad)
		}
	}
}
