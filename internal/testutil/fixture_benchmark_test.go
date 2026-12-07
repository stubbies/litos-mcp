package testutil_test

import (
	"testing"

	"github.com/stubbies/litos-mcp/internal/testutil"
)

func BenchmarkFixtureSearch(b *testing.B) {
	root := testutil.CopyFixtureRepo(b)
	st, _ := testutil.InitFixture(b, root)

	queries := []string{
		"ProcessPayment", "jwt verification", "BillingService", "User",
		"ApiClient", "config", "handlers", "Verify", "Slugify", "Migrate",
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		q := queries[i%len(queries)]
		if _, err := st.Search(q, 10); err != nil {
			b.Fatal(err)
		}
	}
}

func TestBenchmarkSearchRegression(t *testing.T) {
	m := testutil.LoadGoldenMetrics(t)
	root := testutil.CopyFixtureRepo(t)
	st, _ := testutil.InitFixture(t, root)

	for i := 0; i < 50; i++ {
		if _, err := st.Search("ProcessPayment", 10); err != nil {
			t.Fatal(err)
		}
	}

	// Median of 3 samples dampens single-run CI noise; ceiling allows slower GHA runners.
	samples := make([]int64, 3)
	for sample := 0; sample < 3; sample++ {
		result := testing.Benchmark(func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, err := st.Search("ProcessPayment", 10); err != nil {
					b.Fatal(err)
				}
			}
		})
		samples[sample] = result.NsPerOp()
	}
	nsOp := medianInt64(samples)
	if nsOp > m.Benchmarks.SearchNsOpMax {
		t.Fatalf("search regression: %dns/op (median of %v) exceeds ceiling %d", nsOp, samples, m.Benchmarks.SearchNsOpMax)
	}
}

func medianInt64(values []int64) int64 {
	sorted := append([]int64(nil), values...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	return sorted[len(sorted)/2]
}
