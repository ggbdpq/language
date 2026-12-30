package pipeline_test

import (
	"fmt"
	"io"
	"lang-go/internal/pipeline"
	"slices"
	"testing"
)

func TestDiagnosticsPreservesWrappedErrors(t *testing.T) {
	t.Parallel()

	for _, err := range []error{nil, io.EOF} {
		if got := pipeline.Diagnostics(err); len(got) != 0 {
			t.Fatalf("unexpected diagnostics: %v", got)
		}
	}

	want := pipeline.ErrorList{{Code: "E1001", Msg: "invalid source", Line: 7}, {Code: "E3001", Line: 8}}
	for n := 1; n <= len(want); n++ {
		var err error = want[:n]
		for depth := range 16 {
			if got := pipeline.Diagnostics(err); !slices.Equal(got, want[:n]) {
				t.Fatalf("depth %d: got %v, want %v", depth, got, want[:n])
			}

			err = fmt.Errorf("compile source: %w", err)
		}
	}
}
