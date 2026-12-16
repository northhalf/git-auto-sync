package main

import "testing"

// @description    Verifies order-independent environment slice comparison.
//
// @param           t  "test handle used for assertions"
func Test_EnvsEqual(t *testing.T) {
	if !envsEqual([]string{"A=1", "B=2"}, []string{"B=2", "A=1"}) {
		t.Fatal("expected reordered env slices to be equal")
	}
	if envsEqual([]string{"A=1"}, []string{"A=2"}) {
		t.Fatal("expected modified env value not to be equal")
	}
	if envsEqual([]string{"A=1"}, []string{"A=1", "B=2"}) {
		t.Fatal("expected different lengths not to be equal")
	}
}
