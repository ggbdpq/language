package interp_test

import (
	"encoding/json"
	"errors"
	"io"
	"lang-go/internal/interp"
	"math"
	"math/big"
	"strings"
	"testing"
)

// big.Float.Int64 独立给出向零截断、正负溢出饱和的结果。语言另规定 NaN 转为零。
func FuzzFloatToInt(f *testing.F) {
	for _, v := range []float64{0, -1.5, 1.5, 0x1p63, -0x1p63, math.Nextafter(0x1p63, 0), math.Inf(1), math.Inf(-1), math.NaN()} {
		f.Add(math.Float64bits(v))
	}

	it := interp.New(io.Discard)

	f.Fuzz(func(t *testing.T, bits uint64) {
		v := math.Float64frombits(bits)

		var want int64
		if !math.IsNaN(v) {
			want, _ = big.NewFloat(v).Int64()
		}

		got, found, err := it.CallBuiltin("int", []interp.Value{interp.FloatVal(v)})
		if !found || err != nil || got != interp.IntVal(want) {
			t.Fatalf("int(%v) = %v, %v, want %d", v, got, err, want)
		}
	})
}

func FuzzJSONErrorChain(f *testing.F) {
	f.Add("{]", math.NaN())
	f.Add("?", math.Inf(1))
	f.Add("[]", math.Inf(-1))
	f.Add("42", 3.5)
	f.Fuzz(func(t *testing.T, source string, value float64) {
		it := interp.New(io.Discard)

		var raw any

		want := json.NewDecoder(strings.NewReader(source))
		want.UseNumber()

		decodeErr := want.Decode(&raw)
		_, found, err := it.CallBuiltin("jsonParse", []interp.Value{interp.StrVal(source)})
		gotSyntax, _ := errors.AsType[*json.SyntaxError](err)

		wantSyntax, _ := errors.AsType[*json.SyntaxError](decodeErr)
		if !found || (gotSyntax == nil) != (wantSyntax == nil) || gotSyntax != nil && gotSyntax.Offset != wantSyntax.Offset {
			t.Fatalf("jsonParse error = %v, decoder = %v", err, decodeErr)
		}

		_, found, err = it.CallBuiltin("jsonStringify", []interp.Value{interp.FloatVal(value)})
		_, unsupported := errors.AsType[*json.UnsupportedValueError](err)

		nonfinite := math.IsNaN(value) || math.IsInf(value, 0)
		if !found || unsupported != nonfinite || (err != nil) != nonfinite {
			t.Fatalf("jsonStringify(%v) error = %v", value, err)
		}
	})
}
