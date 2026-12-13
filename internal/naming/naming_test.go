package naming

import (
	"reflect"
	"testing"
)

func TestNamesNumbering(t *testing.T) {
	got := Names("h", "b", 2, []string{"h-b-01", "h-b-03", "h-b-02", "other-b-09", "h-bb-07"})
	if want := []string{"h-b-04", "h-b-05"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	got = Names("h", "b", 1, []string{"h-b-99"})
	if want := []string{"h-b-100"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	got = Names("h", "b", 2, nil)
	if want := []string{"h-b-01", "h-b-02"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestNamesSingle(t *testing.T) {
	if got := Names("h", "b", 0, []string{"h-b"}); !reflect.DeepEqual(got, []string{"h-b"}) {
		t.Fatalf("got %v", got)
	}
}
