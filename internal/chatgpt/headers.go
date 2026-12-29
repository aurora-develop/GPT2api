package chatgpt

import (
	"strings"

	"github.com/google/uuid"

	"github.com/aurora-develop/GPT2api/httpclient"
	"github.com/aurora-develop/GPT2api/internal/accounts"
	"github.com/aurora-develop/GPT2api/internal/headerbuilder"
	"github.com/aurora-develop/GPT2api/internal/telemetry"
)

// conversationURL 根据账号类型返回后端 API URL 和 target path。
func conversationURL(account *accounts.Account, path string) (string, string) {
	if account != nil && account.Type == accounts.TypeNoAuth {
		return strings.Replace(BaseURL, "backend-api", "backend-anon", 1) + path, "/backend-anon" + path
	}
	return BaseURL + path, "/backend-api" + path
}

// sentinelURL 根据账号类型返回 sentinel API URL 和 target path。
func sentinelURL(account *accounts.Account, path string) (string, string) {
	if account != nil && account.Type == accounts.TypeNoAuth {
		return strings.Replace(BaseURL, "backend-api", "backend-anon", 1) + path, "/backend-anon" + path
	}
	return BaseURL + path, "/backend-api" + path
}

// conversationHeaders 创建对话请求的 header（无 state）。
func conversationHeaders(account *accounts.Account, chatToken *TurnStile, accept, targetPath, conduitToken, turnTraceID string) httpclient.Headers {
	return conversationHeadersWithState(account, chatToken, accept, targetPath, conduitToken, turnTraceID, nil)
}

// conversationHeadersWithState 创建对话请求的 header（带 state）。
func conversationHeadersWithState(account *accounts.Account, chatToken *TurnStile, accept, targetPath, conduitToken, turnTraceID string, state *ChatClientState) httpclient.Headers {
	conversationID := ""
	deviceID := account.Fingerprint.OaiDeviceID
	if deviceID == "" {
		deviceID = oaiDeviceID
	}
	sessionID := account.Fingerprint.OaiSessionID
	if sessionID == "" {
		sessionID = oaiSessionID
	}
	ua := account.Fingerprint.UserAgent
	if state != nil {
		if state.ConversationID != "" {
			conversationID = state.ConversationID
		}
		if state.DeviceID != "" {
			deviceID = state.DeviceID
		}
		if state.SessionID != "" {
			sessionID = state.SessionID
		}
		if state.UserAgent != "" {
			ua = state.UserAgent
		}
	}

	b := headerbuilder.New().
		WithBaseHeaders(conversationID).
		WithDeviceID(deviceID).
		WithSessionID(sessionID).
		WithUserAgent(ua).
		WithAccept(accept).
		WithContentType("application/json").
		WithTurnTraceID(turnTraceID).
		WithClientSession(telemetry.Default().HeaderValue()).
		WithComposerRateLimit().
		WithImageGenResult().
		WithConduitToken(conduitToken).
		WithConversationHeaders(targetPath).
		WithAuth(account).
		WithCookies(account).
		WithTeamAccount(account)

	// 对齐 2026-12-27 HAR 与 412512 bundle s(e,t,n):
	// finalize 成功拿到 token 时只发 Openai-Sentinel-Chat-Requirements-Token;
	// 仅在尚未 finalize 时回退发 Openai-Sentinel-Chat-Requirements-Prepare-Token。
	if chatToken != nil {
		soToken := chatToken.ensureSOToken(deviceID)
		reqToken := chatToken.ChatRequirementsToken
		if reqToken == "" {
			reqToken = chatToken.TurnStileToken
		}
		prepareToken := ""
		if reqToken == "" {
			prepareToken = chatToken.ChatRequirementsPrepareToken
		}
		b.WithSentinelTokens(headerbuilder.SentinelTokens{
			TurnStileToken:               reqToken,
			ChatRequirementsPrepareToken: prepareToken,
			ProofOfWorkToken:             chatToken.ProofOfWorkToken,
			TurnstileToken:               chatToken.TurnstileToken,
			SOToken:                      soToken,
		})
	}

	return b.Build()
}

// sentinelHeader 创建 sentinel 请求的 header（无 state）。
func sentinelHeader(account *accounts.Account, targetPath string) httpclient.Headers {
	return sentinelHeaderWithState(account, targetPath, nil)
}

// sentinelHeaderWithState 创建 sentinel 请求的 header（带 state）。
func sentinelHeaderWithState(account *accounts.Account, targetPath string, state *ChatClientState) httpclient.Headers {
	conversationID := ""
	deviceID := account.Fingerprint.OaiDeviceID
	if deviceID == "" {
		deviceID = oaiDeviceID
	}
	sessionID := account.Fingerprint.OaiSessionID
	if sessionID == "" {
		sessionID = oaiSessionID
	}
	ua := account.Fingerprint.UserAgent
	if state != nil {
		if state.ConversationID != "" {
			conversationID = state.ConversationID
		}
		if state.DeviceID != "" {
			deviceID = state.DeviceID
		}
		if state.SessionID != "" {
			sessionID = state.SessionID
		}
		if state.UserAgent != "" {
			ua = state.UserAgent
		}
	}
	b := headerbuilder.New().
		WithBaseHeaders(conversationID).
		WithDeviceID(deviceID).
		WithSessionID(sessionID).
		WithUserAgent(ua).
		WithContentType("application/json").
		WithClientSession(telemetry.Default().HeaderValue()).
		WithAuth(account).
		WithTeamAccount(account)
	return b.Build()
}

// imageConversationHeaders 创建图片对话请求的 header（无 state）。
func imageConversationHeaders(account *accounts.Account, turnStile *TurnStile, conduitToken, accept string) httpclient.Headers {
	return imageConversationHeadersWithState(account, turnStile, conduitToken, accept, nil)
}

// imageConversationHeadersWithState 创建图片对话请求的 header（带 state）。
// 对齐 2026-12-27 HAR: 复用 conversationHeadersWithState，使图片 prepare/主请求
// 携带完整的 turn/streaming/telemetry/image-gen-result 与 sentinel header。
func imageConversationHeadersWithState(account *accounts.Account, turnStile *TurnStile, conduitToken, accept string, state *ChatClientState) httpclient.Headers {
	path := "/f/conversation/prepare"
	turnTraceID := uuid.NewString()
	sentinel := (*TurnStile)(nil)
	if accept == "text/event-stream" {
		path = "/f/conversation"
		sentinel = turnStile
	}
	_, targetPath := conversationURL(account, path)
	return conversationHeadersWithState(account, sentinel, accept, targetPath, conduitToken, turnTraceID, state)
}

// conversationFetchHeaders 创建查询对话的 header。
func conversationFetchHeaders(account *accounts.Account) httpclient.Headers {
	header := baseHeaderFromAccount(account)
	header.Set("Accept", "*/*")
	header.Set("X-Openai-Image-Gen-Result", "1")
	if account != nil && account.Token != "" {
		header.Set("Authorization", "Bearer "+account.Token)
	}
	if account != nil && account.PUID != "" {
		header.Set("Cookie", "_puid="+account.PUID+";")
	}
	setTeamAccountHeader(header, account)
	return header
}
