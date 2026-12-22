package metrics

import (
	"strconv"
	"testing"
	"time"
)

func BenchmarkRecordParallel(b *testing.B) {
	attempts := make([]Attempt, 10)
	for i := range attempts {
		attempts[i] = Attempt{
			Time: time.Now(), Alias: "fast", Provider: "provider", Model: "model-" + strconv.Itoa(i),
			Stream: true, Status: 200, Latency: 250 * time.Millisecond,
			PromptTokens: 1000, CompletionTokens: 200,
		}
	}
	reg := New()

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for i := 0; pb.Next(); i++ {
			reg.Record(attempts[i%len(attempts)])
		}
	})
}
