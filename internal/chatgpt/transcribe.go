package chatgpt

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	"github.com/bogdanfinn/websocket"
	"github.com/google/uuid"

	"github.com/aurora-develop/GPT2api/httpclient"
	"github.com/aurora-develop/GPT2api/internal/accounts"
)

// TranscribeResult 是 ChatGPT /backend-api/transcribe 的响应。
// 上游通常返回纯文本,也可能返回 JSON 包裹。
type TranscribeResult struct {
	Text string `json:"text,omitempty"`
}

var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"")

func escapeQuotes(s string) string {
	return quoteEscaper.Replace(s)
}

// TranscribeAudio 调用 ChatGPT 语音转文字接口。
//
// 对齐 2026-12-27 HAR 与前端 518617 bundle:
//   - 常规文件上传走 POST /backend-api/transcribe（携带真实 MIME part Content-Type 与完整浏览器头）
//   - 当 /transcribe 不可用（404/405/410/501）且输入为 PCM16 WAV 时，自动回退到新版 WebSocket
//     wss://chatgpt.com/backend-api/dictation/stream 流式听写协议。
func TranscribeAudio(client httpclient.Client, account *accounts.Account, proxy string, audioData []byte, filename, mimeType, language string) (string, int, error) {
	if proxy != "" {
		client.SetProxy(proxy)
	}
	if account == nil || account.Token == "" || account.Type == accounts.TypeNoAuth {
		return "", http.StatusBadRequest, fmt.Errorf("audio transcription requires a logged-in ChatGPT access token")
	}
	if len(audioData) == 0 {
		return "", http.StatusBadRequest, fmt.Errorf("empty audio data")
	}
	if filename == "" {
		filename = "audio.mp3"
	}
	if mimeType == "" {
		mimeType = "audio/mpeg"
	}

	// 构建 multipart body（显式设置 part Content-Type，对齐 518617 bundle）
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	partHeader := make(textproto.MIMEHeader)
	partHeader.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, escapeQuotes(filename)))
	partHeader.Set("Content-Type", mimeType)
	partWriter, err := w.CreatePart(partHeader)
	if err != nil {
		return "", http.StatusInternalServerError, fmt.Errorf("create form file: %w", err)
	}
	if _, err := partWriter.Write(audioData); err != nil {
		return "", http.StatusInternalServerError, fmt.Errorf("write audio data: %w", err)
	}

	// language 字段(可选)
	if lang := strings.TrimSpace(language); lang != "" {
		if err := w.WriteField("language", lang); err != nil {
			return "", http.StatusInternalServerError, fmt.Errorf("write language field: %w", err)
		}
	}

	if err := w.Close(); err != nil {
		return "", http.StatusInternalServerError, fmt.Errorf("close multipart writer: %w", err)
	}

	// 请求头（对齐 2026-12-27 HAR）
	header := baseHeaderFromAccount(account)
	header.Set("Accept", "*/*")
	header.Set("Content-Type", w.FormDataContentType())
	if account.Token != "" {
		header.Set("Authorization", "Bearer "+account.Token)
	}
	if account.PUID != "" {
		header.Set("Cookie", "_puid="+account.PUID+";")
	}
	setTeamAccountHeader(header, account)

	did := account.Fingerprint.OaiDeviceID
	if did == "" {
		did = oaiDeviceID
	}
	didCookie := &http.Cookie{
		Name:  "oai-did",
		Value: did,
		Path:  "/",
	}
	cookies := append([]*http.Cookie{}, BasicCookies...)
	cookies = append(cookies, didCookie)

	// 发送请求
	requestURL := BaseURL + "/transcribe"
	response, err := client.Request(http.MethodPost, requestURL, header, cookies, &buf)
	if err != nil {
		return "", http.StatusInternalServerError, fmt.Errorf("transcribe request failed: %w", err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return "", http.StatusInternalServerError, fmt.Errorf("read transcribe response: %w", err)
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		// 若 /transcribe 已下线且输入为 PCM16 WAV，自动降级走新版 dictation/stream WebSocket。
		if response.StatusCode == http.StatusNotFound ||
			response.StatusCode == http.StatusMethodNotAllowed ||
			response.StatusCode == http.StatusGone ||
			response.StatusCode == http.StatusNotImplemented {
			if pcm, sampleRate, ok := extractWAVPCM16Mono(audioData); ok {
				return TranscribeDictationStream(account, proxy, pcm, sampleRate)
			}
		}
		return "", response.StatusCode, fmt.Errorf("transcribe failed (HTTP %d): %s", response.StatusCode, string(body))
	}

	// 解析响应:上游可能返回纯文本或 JSON
	text := strings.TrimSpace(string(body))
	if text == "" {
		return "", http.StatusOK, nil
	}

	var result TranscribeResult
	if err := json.Unmarshal(body, &result); err == nil && result.Text != "" {
		return result.Text, http.StatusOK, nil
	}

	text = strings.Trim(text, `"'`)
	return text, http.StatusOK, nil
}

// buildDictationStreamURL 构造新版语音听写 WebSocket URL（对齐 2026-12-27 HAR）。
func buildDictationStreamURL(attemptID string) string {
	wsBase := BaseURL
	switch {
	case strings.HasPrefix(wsBase, "https://"):
		wsBase = "wss://" + strings.TrimPrefix(wsBase, "https://")
	case strings.HasPrefix(wsBase, "http://"):
		wsBase = "ws://" + strings.TrimPrefix(wsBase, "http://")
	}
	q := url.Values{}
	q.Set("client_type", "web")
	q.Set("dictation_surface", "composer")
	q.Set("dictation_attempt_id", attemptID)
	return wsBase + "/dictation/stream?" + q.Encode()
}

// TranscribeDictationStream 通过新版 wss://chatgpt.com/backend-api/dictation/stream
// 完成 PCM16 单声道音频的流式转写（对齐 2026-12-27 HAR har1[346]）。
func TranscribeDictationStream(account *accounts.Account, proxy string, pcm16 []byte, sampleRateHz int) (string, int, error) {
	if account == nil || account.Token == "" || account.Type == accounts.TypeNoAuth {
		return "", http.StatusBadRequest, fmt.Errorf("dictation requires a logged-in ChatGPT access token")
	}
	if len(pcm16) == 0 {
		return "", http.StatusBadRequest, fmt.Errorf("empty pcm16 audio data")
	}
	if sampleRateHz <= 0 {
		sampleRateHz = 48000
	}

	attemptID := uuid.NewString()
	sessionID := uuid.NewString()
	wsURL := buildDictationStreamURL(attemptID)

	dialer := websocket.Dialer{
		HandshakeTimeout: 15 * time.Second,
		Proxy:            fhttp.ProxyFromEnvironment,
		Subprotocols:     []string{"chatgpt-dictation", "openai-bearer." + account.Token},
	}
	if proxyFunc, err := websocketProxyFunc(proxy); err != nil {
		return "", http.StatusInternalServerError, err
	} else if proxyFunc != nil {
		dialer.Proxy = proxyFunc
	}

	ua := account.Fingerprint.UserAgent
	if ua == "" {
		ua = defaultUserAgent()
	}
	header := fhttp.Header{}
	header.Set("Origin", "https://chatgpt.com")
	header.Set("User-Agent", ua)
	header.Set("Accept-Language", "zh-CN,zh;q=0.9,en-US;q=0.8,en;q=0.7")

	conn, resp, err := dialer.Dial(wsURL, header)
	if err != nil {
		status := http.StatusBadGateway
		if resp != nil {
			status = resp.StatusCode
		}
		return "", status, fmt.Errorf("dictation websocket dial failed: %w", err)
	}
	defer conn.Close()

	// 1. 发送 session.start（字段完全对齐 2026-12-27 HAR）
	startMsg := map[string]interface{}{
		"type":                 "session.start",
		"dictation_session_id": sessionID,
		"attempt_id":           attemptID,
		"client_capabilities":  []string{"server_stop_requested"},
		"config": map[string]interface{}{
			"input_audio_format":          "pcm16",
			"sample_rate_hz":              sampleRateHz,
			"num_channels":                1,
			"max_buffer_size_bytes":       4194304,
			"max_utterance_duration_ms":   30000,
			"session_ttl_ms":              300000,
			"provider_mode":               "streaming_sse",
			"transcript_delivery_mode":    "segment",
			"session_asset_mode":          "session_wav",
			"session_asset_delivery_mode": "reserved",
			"vad": map[string]interface{}{
				"type":                "server_vad",
				"threshold":           0.5,
				"prefix_padding_ms":   300,
				"silence_duration_ms": 500,
			},
		},
	}
	if err := conn.WriteJSON(startMsg); err != nil {
		return "", http.StatusBadGateway, fmt.Errorf("dictation session.start failed: %w", err)
	}

	// 2. 分片发送 audio.append（每片约 100ms PCM16）
	chunkBytes := sampleRateHz * 2 / 10
	if chunkBytes < 3200 {
		chunkBytes = 3200
	}
	if chunkBytes%2 != 0 {
		chunkBytes++
	}
	rttSample := 0
	for offset := 0; offset < len(pcm16); offset += chunkBytes {
		end := offset + chunkBytes
		if end > len(pcm16) {
			end = len(pcm16)
		}
		frame := map[string]interface{}{
			"type":  "audio.append",
			"audio": base64.StdEncoding.EncodeToString(pcm16[offset:end]),
		}
		if (offset/chunkBytes)%10 == 0 {
			frame["rtt_sample_id"] = rttSample
			rttSample++
		}
		if err := conn.WriteJSON(frame); err != nil {
			return "", http.StatusBadGateway, fmt.Errorf("dictation audio.append failed: %w", err)
		}
	}

	// 3. 发送 session.close 触发最终转写结果
	if err := conn.WriteJSON(map[string]string{"type": "session.close"}); err != nil {
		return "", http.StatusBadGateway, fmt.Errorf("dictation session.close failed: %w", err)
	}

	// 4. 读取事件，收集 transcript.final（或最新 transcript.segment）
	var finalParts []string
	var lastSegment string
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			if len(finalParts) > 0 || lastSegment != "" {
				break
			}
			return "", http.StatusBadGateway, fmt.Errorf("dictation read failed: %w", err)
		}
		var ev struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &ev) != nil {
			continue
		}
		switch ev.Type {
		case "transcript.segment":
			if ev.Text != "" {
				lastSegment = ev.Text
			}
		case "transcript.final":
			if ev.Text != "" {
				finalParts = append(finalParts, ev.Text)
				lastSegment = ""
			}
		case "asset.ready", "session.closed":
			goto done
		case "error":
			return "", http.StatusBadGateway, fmt.Errorf("dictation error: %s", ev.Message)
		}
	}

done:
	if len(finalParts) == 0 && lastSegment != "" {
		finalParts = append(finalParts, lastSegment)
	}
	return strings.TrimSpace(strings.Join(finalParts, " ")), http.StatusOK, nil
}

// extractWAVPCM16Mono 从标准 RIFF/WAVE PCM16 文件提取单声道 PCM16 字节与采样率。
// 若为多声道则自动平均混音为单声道；非 PCM16 WAV 返回 ok=false。
func extractWAVPCM16Mono(data []byte) ([]byte, int, bool) {
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, 0, false
	}
	var (
		audioFormat   uint16
		numChannels   uint16
		sampleRate    uint32
		bitsPerSample uint16
		fmtFound      bool
		pcmData       []byte
	)
	offset := 12
	for offset+8 <= len(data) {
		chunkID := string(data[offset : offset+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		chunkStart := offset + 8
		chunkEnd := chunkStart + chunkSize
		if chunkEnd > len(data) {
			chunkEnd = len(data)
		}
		switch chunkID {
		case "fmt ":
			if chunkEnd-chunkStart >= 16 {
				audioFormat = binary.LittleEndian.Uint16(data[chunkStart : chunkStart+2])
				numChannels = binary.LittleEndian.Uint16(data[chunkStart+2 : chunkStart+4])
				sampleRate = binary.LittleEndian.Uint32(data[chunkStart+4 : chunkStart+8])
				bitsPerSample = binary.LittleEndian.Uint16(data[chunkStart+14 : chunkStart+16])
				fmtFound = true
			}
		case "data":
			pcmData = data[chunkStart:chunkEnd]
		}
		offset = chunkStart + chunkSize
		if chunkSize%2 == 1 {
			offset++
		}
	}
	if !fmtFound || audioFormat != 1 || bitsPerSample != 16 || numChannels == 0 || sampleRate == 0 || len(pcmData) < 2 {
		return nil, 0, false
	}
	if numChannels == 1 {
		return pcmData, int(sampleRate), true
	}
	frameSize := int(numChannels) * 2
	frames := len(pcmData) / frameSize
	mono := make([]byte, frames*2)
	for i := 0; i < frames; i++ {
		var sum int32
		for ch := 0; ch < int(numChannels); ch++ {
			off := i*frameSize + ch*2
			sum += int32(int16(binary.LittleEndian.Uint16(pcmData[off : off+2])))
		}
		avg := int16(sum / int32(numChannels))
		binary.LittleEndian.PutUint16(mono[i*2:i*2+2], uint16(avg))
	}
	return mono, int(sampleRate), true
}
