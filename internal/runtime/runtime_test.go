package runtime

import (
	"reflect"
	"testing"
)

func TestMergeEnv(t *testing.T) {
	got := mergeEnv([]string{"HOME=/h", "TERM=x", "PATH=/bin"}, []string{"HOME=/other", "FOO=1"})
	want := []string{"TERM=x", "PATH=/bin", "HOME=/other", "FOO=1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if got := mergeEnv([]string{"A=1"}, nil); !reflect.DeepEqual(got, []string{"A=1"}) {
		t.Fatalf("no extra: %v", got)
	}
}
