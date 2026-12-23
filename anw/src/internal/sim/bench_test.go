package sim

import "testing"

func BenchmarkFullStack(b *testing.B) {
	for i := 0; i < b.N; i++ {
		fingerprint(int64(i + 1))
	}
}
