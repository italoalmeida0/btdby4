package codec

import (
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"
)

func TestCountBPEScanMatchesHeap(t *testing.T) {
	f := getFast()
	samples := []string{
		"ab", "abc", "hello", "supercalifragilisticexpialidocious",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"abababababababababababababababababababab",
		"function_call_output_parameters_validation_schema",
		`{"city":"São Paulo","temp":25.5,"emoji":"🚀🔥✨"}`,
		"こんにちは世界これはテスト文字列です",
		"\xff\xfe\xfd\x80\x81\x82\xc0\xc1\xf5\xf6\xf7\x00\x01\x02",
		strings.Repeat("==!@#$%^&*()_+-=[]{}|;':\",./<>?", 4),
		strings.Repeat("TheQuickBrownFoxJumpsOverTheLazyDog0123456789", 3),
	}
	rng := rand.New(rand.NewSource(42))
	alphabet := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 _-./:{}\"'\n\t"
	for i := 0; i < 400; i++ {
		n := 2 + rng.Intn(90)
		buf := make([]byte, n)
		for j := range buf {
			if i%5 == 0 {
				buf[j] = byte(rng.Intn(256))
			} else {
				buf[j] = alphabet[rng.Intn(len(alphabet))]
			}
		}
		samples = append(samples, string(buf))
	}
	for idx, s := range samples {
		want := f.countBPEScan(s)
		got := f.countBPE(s)
		if got != want {
			t.Fatalf("sample %d (len=%d, %q): countBPE=%d != countBPEScan=%d", idx, len(s), s, got, want)
		}
	}
}

func TestFastCountEdgeCases(t *testing.T) {
	cases := []string{
		"",
		" ",
		"\x7f",
		"\x7f\x7f\x7f",
		"\xff\xfe\x80\xc0",
		"hello\xffworld",
		"٠١٢٣٤٥٦٧٨٩",
		"🚀🔥💯🎉",
		strings.Repeat("x", 100_000),
		strings.Repeat("!", 4096),
	}
	for _, s := range cases {
		n := FastCount(s)
		if len(s) == 0 && n != 0 {
			t.Errorf("empty string returned %d", n)
		}
		if n < 0 {
			t.Errorf("negative token count %d for len=%d", n, len(s))
		}
	}
	// Verify DEL-only returns 0 while regular text matches.
	if got := FastCount("\x7f"); got != 0 {
		t.Errorf("DEL count = %d, want 0", got)
	}
	// Verify Unicode 3-digit grouping works cleanly on multi-byte digits.
	if got := FastCount("٠١٢٣٤٥"); got <= 0 {
		t.Errorf("expected positive count for Unicode digits, got %d", got)
	}
}

func TestFastCountConcurrentAndBoundedCache(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				s := fmt.Sprintf("worker-%d-iter-%d: %s", id, i%40, strings.Repeat("token counting concurrency check ", 6))
				n1 := FastCount(s)
				n2 := FastCount(s)
				if n1 != n2 || n1 <= 0 {
					t.Errorf("inconsistent count: %d vs %d", n1, n2)
				}
			}
		}(g)
	}
	wg.Wait()

	for i := range textCacheShards {
		sh := &textCacheShards[i]
		sh.mu.RLock()
		b := sh.bytes
		l := len(sh.m)
		sh.mu.RUnlock()
		if b > textCacheShardMaxBytes {
			t.Errorf("shard %d exceeded byte cap: %d > %d", i, b, textCacheShardMaxBytes)
		}
		if l > textCacheShardMaxEntries {
			t.Errorf("shard %d exceeded entry cap: %d > %d", i, l, textCacheShardMaxEntries)
		}
	}
}
