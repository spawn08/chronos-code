package security

import (
	"bytes"
	"testing"
)

func BenchmarkShellOutputSustained(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{{"small", 256}, {"pipe", 32 << 10}} {
		b.Run(tc.name, func(b *testing.B) {
			var out shellOutput
			chunk := bytes.Repeat([]byte("x"), tc.size)
			for i := 0; i <= shellBufferLimit/len(chunk); i++ {
				_, _ = out.Write(chunk)
			}
			b.SetBytes(int64(len(chunk)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, _ = out.Write(chunk)
			}
		})
	}
}
