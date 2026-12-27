package util

import (
	"log/slog"
	"math/rand"
	"sync"

	"github.com/tiktoken-go/tokenizer"
)

// RandomLanguage 返回一个随机但偏好英文的 navigator.language(全英文环境,避免风控)。
// 已剔除 zh-Hans/zh-Hant 等中文 locale,只保留 en-US/en-GB/en 等英文及常见欧洲语种作为多样性来源。
func RandomLanguage() string {
	languages := []string{"en-US", "en-GB", "en", "en-AU", "en-CA", "en-NZ", "en-IE", "en-ZA"}
	return languages[rand.Intn(len(languages))]
}

func RandomHexadecimalString() string {
	const charset = "0123456789abcdef"
	const length = 16 // The length of the string you want to generate
	b := make([]byte, length)
	for i := range b {
		b[i] = charset[rand.Intn(len(charset))]
	}
	return string(b)
}

// cl100k_base 与原先的 GPT-3.5 Turbo 计数规则一致。词表随程序编译，按进程初始化一次。
var loadTokenizer = sync.OnceValue(func() tokenizer.Codec {
	enc, err := tokenizer.Get(tokenizer.Cl100kBase)
	if err != nil {
		slog.Error("initialize tokenizer", "error", err)
		return nil
	}
	return enc
})

// WarmTokenizer 在启动时预热内置词表。
func WarmTokenizer() { loadTokenizer() }

// CountToken 直接计数，省去构造完整 token 列表的开销。
func CountToken(input string) int {
	if input == "" {
		return 0
	}
	enc := loadTokenizer()
	if enc == nil {
		return 0
	}
	count, err := enc.Count(input)
	if err != nil {
		slog.Warn("count tokens", "error", err)
		return 0
	}
	return count
}
