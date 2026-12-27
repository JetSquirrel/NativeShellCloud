package main

import (
	"reflect"
	"testing"
)

func TestExtractDirFlag(t *testing.T) {
	cases := []struct {
		in   []string
		dir  string
		rest []string
	}{
		{[]string{"-C", "proj", "status"}, "proj", []string{"status"}},
		{[]string{"status", "-C", "proj"}, "proj", []string{"status"}},
		{[]string{"init", "sub", "-C=root", "--owner", "a@b.c"}, "root", []string{"init", "sub", "--owner", "a@b.c"}},
		{[]string{"status", "--", "-C", "lit"}, ".", []string{"status", "--", "-C", "lit"}},
	}
	for _, tc := range cases {
		dir, rest, err := extractDirFlag(tc.in)
		if err != nil {
			t.Fatalf("%v: %v", tc.in, err)
		}
		if dir != tc.dir || !reflect.DeepEqual(rest, tc.rest) {
			t.Errorf("%v: got (%q, %v), want (%q, %v)", tc.in, dir, rest, tc.dir, tc.rest)
		}
	}
	if _, _, err := extractDirFlag([]string{"status", "-C"}); err == nil {
		t.Error("missing -C arg should fail")
	}
}
