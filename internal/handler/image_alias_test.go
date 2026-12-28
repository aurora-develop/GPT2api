package handler

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurora-develop/GPT2api/httpclient"
	"github.com/aurora-develop/GPT2api/internal/accounts"
	"github.com/aurora-develop/GPT2api/internal/chatgpt"
	"github.com/aurora-develop/GPT2api/internal/config"
	"github.com/aurora-develop/GPT2api/internal/httpstream"
	"github.com/gin-gonic/gin"
)

type aliasImageClient struct {
	modelsTestClient
	t *testing.T
}

func (f *aliasImageClient) Request(method httpclient.HttpMethod, url string, headers httpclient.Headers, cookies []*http.Cookie, body io.Reader) (*http.Response, error) {
	f.t.Helper()
	var payload struct{ Model string }
	if err := json.NewDecoder(body).Decode(&payload); err != nil || payload.Model != "auto" {
		f.t.Fatalf("Web model = %q, error = %v", payload.Model, err)
	}
	f.status = 200
	switch f.calls {
	case 0:
		if url != chatgpt.BaseURL+"/f/conversation/prepare" {
			f.t.Fatalf("prepare URL = %s", url)
		}
		f.body = `{"conduit_token":"test"}`
	case 1:
		if url != chatgpt.BaseURL+"/f/conversation" {
			f.t.Fatalf("conversation URL = %s", url)
		}
		f.body = `data: {"result":"data:image/png;base64,YWJj"}` + "\n\ndata: [DONE]\n\n"
	default:
		f.t.Fatalf("unexpected request to %s", url)
	}
	return f.modelsTestClient.Request(method, url, headers, cookies, body)
}

func TestGatewayImageAliases(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"", "gpt-image-2.6"}, {"auto", "gpt-image-2.6"},
		{"gpt-image-2.6-sunburst", "gpt-image-2.6-sunburst"},
		{"gpt-image-2.6-flare", "gpt-image-2.6-flare"},
	} {
		for _, mode := range []string{"json", "sse"} {
			t.Run(tc.input+"/"+mode, func(t *testing.T) {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
				client := &aliasImageClient{t: t}
				job := newImageJob(c, client, &accounts.Account{Type: accounts.TypeFree}, &chatgpt.TurnStile{}, "draw a cat", tc.input, "b64_json", 1)
				job.stream = mode == "sse"
				expected := 1
				if job.stream {
					httpstream.WriteImageStreamHeader(c)
					expected = 3
				}
				job.run(nil, nil)
				body := w.Body.String()
				if w.Code != 200 || client.calls != 2 || strings.Count(body, `"model":"`+tc.want+`"`) != expected || !strings.Contains(body, `"b64_json":"YWJj"`) {
					t.Fatalf("status=%d calls=%d body=%s", w.Code, client.calls, body)
				}
			})
		}
	}
}

func TestListImageAliasesOnce(t *testing.T) {
	client := &modelsTestClient{status: 200, body: `{"models":[{"slug":"auto"},{"slug":"gpt-image-2.6-flare"},{"slug":"gpt-image-2.6-flare"},{"slug":"dall-e-3"},{"slug":"gpt-image-2"}]}`}
	pool := accounts.NewPool([]*accounts.Account{modelTestAccount(accounts.TypeFree, client)})
	w := requestModels(NewModelsHandler(pool, &config.Config{}), "", "")
	for _, id := range []string{"auto", "gpt-image-2.6", "gpt-image-2.6-sunburst", "gpt-image-2.6-flare"} {
		if strings.Count(w.Body.String(), `"id":"`+id+`"`) != 1 || strings.Count(w.Body.String(), `"id":`) != 4 {
			t.Fatalf("model list: %s", w.Body.String())
		}
	}
}
