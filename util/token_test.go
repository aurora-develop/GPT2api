package util

import (
	"sync"
	"testing"

	"github.com/tiktoken-go/tokenizer"
)

func TestCountTokenMatchesUncachedEncoder(t *testing.T) {
	fresh, err := tokenizer.ForModel(tokenizer.GPT35Turbo)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]int{"": 0, "hello": 1, "hello world": 2, "<|endoftext|>": 7}
	for _, s := range []string{"你好，世界", "<|endoftext|> literal", "code:\n\tfunc main() {}\n", "🙂 mixed 文本"} {
		ids, _, err := fresh.Encode(s)
		if err != nil {
			t.Fatal(err)
		}
		cases[s] = len(ids)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			WarmTokenizer()
			for s, want := range cases {
				if got := CountToken(s); got != want {
					t.Errorf("CountToken(%q) = %d, want %d", s, got, want)
				}
			}
		})
	}
	wg.Wait()
}
