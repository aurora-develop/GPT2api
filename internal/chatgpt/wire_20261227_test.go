package chatgpt

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aurora-develop/GPT2api/internal/accounts"
)

func TestPOSTSentinelFinalizeSendsProofAndTurnstileInBody(t *testing.T) {
	client := &fakeHTTPClient{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"persona":"chatgpt-freeaccount","token":"final-token-xyz","expire_after":540}`)),
		},
	}
	acct := &accounts.Account{Type: accounts.TypeFree, Token: "access-token"}

	res, status, err := POSTSentinelFinalizeWithState(client, acct, "prep-tok", "gAAAAABpow~S", "ts-tok", nil)
	if err != nil {
		t.Fatalf("POSTSentinelFinalizeWithState error: %v", err)
	}
	if status != http.StatusOK || res.Token != "final-token-xyz" {
		t.Fatalf("unexpected finalize response: status=%d res=%+v", status, res)
	}

	var body map[string]string
	if err := json.Unmarshal([]byte(client.body), &body); err != nil {
		t.Fatalf("finalize body invalid json: %v", err)
	}
	if body["prepare_token"] != "prep-tok" || body["proofofwork"] != "gAAAAABpow~S" || body["turnstile"] != "ts-tok" {
		t.Fatalf("finalize body mismatch: %+v", body)
	}
	if client.headers["Openai-Sentinel-Proof-Token"] != "" || client.headers["Openai-Sentinel-Turnstile-Token"] != "" {
		t.Fatalf("finalize headers should not carry proof/turnstile tokens: %+v", client.headers)
	}
	if client.headers["X-Openai-Target-Path"] != "" || client.headers["X-Openai-Target-Route"] != "" {
		t.Fatalf("sentinel headers should not carry removed X-Openai-Target-* headers: %+v", client.headers)
	}
}

func TestConversationHeadersUseFinalizedChatRequirementsToken(t *testing.T) {
	ts := &TurnStile{
		TurnStileToken:               "final-req-token",
		ChatRequirementsToken:        "final-req-token",
		ChatRequirementsPrepareToken: "prep-token",
		ProofOfWorkToken:             "gAAAAABpow~S",
		TurnstileToken:               "ts-token",
	}
	acct := &accounts.Account{
		Type:  accounts.TypeFree,
		Token: "access-token",
		Fingerprint: accounts.BrowserFingerprint{
			OaiDeviceID: "dev-123",
		},
	}

	h := conversationHeadersWithState(acct, ts, "text/event-stream", "/backend-api/f/conversation", "cond-tok", "trace-1", nil)
	if h["Openai-Sentinel-Chat-Requirements-Token"] != "final-req-token" {
		t.Fatalf("Chat-Requirements-Token = %q, want final-req-token", h["Openai-Sentinel-Chat-Requirements-Token"])
	}
	if h["Openai-Sentinel-Chat-Requirements-Prepare-Token"] != "" {
		t.Fatalf("Prepare-Token should be omitted when finalized token is present, got %q", h["Openai-Sentinel-Chat-Requirements-Prepare-Token"])
	}
	if h["X-Openai-Image-Gen-Result"] != "1" {
		t.Fatalf("X-Openai-Image-Gen-Result = %q, want 1", h["X-Openai-Image-Gen-Result"])
	}
	if h["X-Openai-Target-Path"] != "" || h["X-Openai-Target-Route"] != "" {
		t.Fatalf("removed X-Openai-Target-* should not be present: %+v", h)
	}
}

func TestBaseHeaderFromAccountSyncsDidAndClientSession(t *testing.T) {
	acct := &accounts.Account{
		Type:  accounts.TypeFree,
		Token: "tok",
		Fingerprint: accounts.BrowserFingerprint{
			OaiDeviceID: "acct-device-uuid",
		},
	}
	h := baseHeaderFromAccount(acct)
	if h["Oai-Device-Id"] != "acct-device-uuid" || h["Oai-Did"] != "acct-device-uuid" {
		t.Fatalf("device id mismatch: Oai-Device-Id=%q Oai-Did=%q", h["Oai-Device-Id"], h["Oai-Did"])
	}
	if !strings.Contains(h["Oai-Client-Session"], `"client_session_id"`) {
		t.Fatalf("Oai-Client-Session missing: %q", h["Oai-Client-Session"])
	}
}

func TestUploadFileWithOptionsMaskUsesProcessUploadStream(t *testing.T) {
	client := &sequentialHTTPClient{
		responses: []*http.Response{
			{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"status":"success","file_id":"file_00000000b8709210a121a8140ee63698","upload_url":"https://blob.example/files/raw"}`)),
			},
			{
				StatusCode: http.StatusCreated,
				Body:       io.NopCloser(strings.NewReader("")),
			},
			{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("event: done\ndata: {}\n\n")),
			},
		},
	}
	acct := &accounts.Account{Type: accounts.TypeFree, Token: "tok"}
	storeInLibrary := false
	uploaded, status, err := UploadFileWithOptions(client, acct, "", "image-mask.png", "image/png", []byte("\x89PNG\r\n\x1a\nfake"), UploadOptions{
		UseCase:        "dalle_agent",
		EntrySurface:   "image_edit_mask",
		StoreInLibrary: &storeInLibrary,
	})
	if err != nil || status != http.StatusOK {
		t.Fatalf("UploadFileWithOptions failed: status=%d err=%v", status, err)
	}
	if uploaded.FileID != "file_00000000b8709210a121a8140ee63698" {
		t.Fatalf("FileID = %q", uploaded.FileID)
	}
	if len(client.requests) != 3 {
		t.Fatalf("request count = %d, want 3", len(client.requests))
	}

	// Step 1: POST /files
	var step1 map[string]any
	if err := json.Unmarshal([]byte(client.requests[0].body), &step1); err != nil {
		t.Fatalf("step1 body invalid json: %v", err)
	}
	if step1["entry_surface"] != "image_edit_mask" || step1["use_case"] != "dalle_agent" || step1["store_in_library"] != false {
		t.Fatalf("step1 fields mismatch: %+v", step1)
	}
	if step1["supports_direct_azure_multipart"] != true || step1["client_resolved_mime_type"] != "image/png" {
		t.Fatalf("step1 new upload fields missing: %+v", step1)
	}

	// Step 2: PUT blob
	if client.requests[1].headers["X-Ms-Blob-Content-Type"] != "image/png" {
		t.Fatalf("step2 missing X-Ms-Blob-Content-Type: %+v", client.requests[1].headers)
	}

	// Step 3: POST /files/process_upload_stream
	if !strings.HasSuffix(client.requests[2].url, "/files/process_upload_stream") {
		t.Fatalf("step3 url = %q, want /files/process_upload_stream", client.requests[2].url)
	}
	var step3 map[string]any
	if err := json.Unmarshal([]byte(client.requests[2].body), &step3); err != nil {
		t.Fatalf("step3 body invalid json: %v", err)
	}
	if step3["entry_surface"] != "image_edit_mask" || step3["file_id"] != "file_00000000b8709210a121a8140ee63698" || step3["use_case"] != "dalle_agent" {
		t.Fatalf("step3 fields mismatch: %+v", step3)
	}
}

func TestGeneratePictureConversationImagesWithEditInpaintingWireShape(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"p":"/conversation_id","o":"replace","v":"conv-edit-1"}`,
		`data: {"v":{"message":{"id":"msg-1","author":{"role":"tool"},"content":{"content_type":"multimodal_text","parts":[{"asset_pointer":"sediment://file_00000000c574921084f6c5d6e2636eb6","content_type":"image_asset_pointer"}]},"recipient":"all"},"conversation_id":"conv-edit-1"}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	client := &sequentialHTTPClient{
		responses: []*http.Response{
			{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"ok","conduit_token":"cond-img"}`))},
			{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sse))},
			{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://chatgpt.com/backend-api/estuary/content?id=file_00000000c574921084f6c5d6e2636eb6"}`))},
		},
	}
	acct := &accounts.Account{Type: accounts.TypeFree, Token: "tok"}
	ts := &TurnStile{
		ChatRequirementsToken: "req-tok",
		ProofOfWorkToken:      "gAAAAABpow~S",
		TurnstileToken:        "ts-tok",
	}
	refs := []ImageEditReference{{
		FileID:        "file_000000008408921087381ec79d3599ca",
		Width:         1312,
		Height:        1199,
		Size:          2228645,
		Filename:      "generated-image.png",
		OriginalGenID: "d303ac66-9a11-4864-8efb-1dd9527fc51a",
	}}
	mask := &ImageEditReference{
		FileID:   "file_00000000b8709210a121a8140ee63698",
		Filename: "image-mask.png",
	}

	results, _, err := GeneratePictureConversationImagesWithEdit(client, acct, ts, "移除此图像中的选定区域", "gpt-image-2", "", refs, mask)
	if err != nil {
		t.Fatalf("GeneratePictureConversationImagesWithEdit error: %v", err)
	}
	if len(results) != 1 || !strings.Contains(results[0].URL, "estuary/content?id=file_00000000c574921084f6c5d6e2636eb6") {
		t.Fatalf("results = %+v", results)
	}

	// Verify /f/conversation body (request index 1)
	var body map[string]any
	if err := json.Unmarshal([]byte(client.requests[1].body), &body); err != nil {
		t.Fatalf("conversation body invalid json: %v", err)
	}
	for _, legacy := range []string{"conversation_mode", "enable_message_followups", "supports_buffering", "thinking_effort", "paragen_cot_summary_display_override"} {
		if _, ok := body[legacy]; ok {
			t.Fatalf("image edit body still has legacy field %s", legacy)
		}
	}
	if body["supports_bazaar_bottom_staging"] != true || body["supports_bazaar_ad_follow_ups"] != true {
		t.Fatalf("missing bazaar capability flags: %+v", body)
	}
	msgs := body["messages"].([]any)
	msg := msgs[0].(map[string]any)
	content := msg["content"].(map[string]any)
	parts := content["parts"].([]any)
	imgPart := parts[0].(map[string]any)
	if imgPart["asset_pointer"] != "sediment://file_000000008408921087381ec79d3599ca" {
		t.Fatalf("asset_pointer = %#v, want sediment://file_...", imgPart["asset_pointer"])
	}
	meta := msg["metadata"].(map[string]any)
	dalle := meta["dalle"].(map[string]any)
	op := dalle["from_client"].(map[string]any)["operation"].(map[string]any)
	if op["type"] != "inpainting" || op["original_file_id"] != refs[0].FileID || op["mask_file_id"] != mask.FileID || op["original_gen_id"] != refs[0].OriginalGenID {
		t.Fatalf("dalle operation mismatch: %+v", op)
	}

	// Verify download URL used new /files/download/{file_id} route (request index 2)
	if !strings.Contains(client.requests[2].url, "/files/download/file_00000000c574921084f6c5d6e2636eb6?") {
		t.Fatalf("download url = %q, want /files/download/{file_id}", client.requests[2].url)
	}
	if client.requests[1].headers["X-Openai-Image-Gen-Result"] != "1" {
		t.Fatalf("image conversation missing X-Openai-Image-Gen-Result=1")
	}
}

func TestGetTTSAlignsHeadersAndOptionalVoice(t *testing.T) {
	client := &sequentialHTTPClient{
		responses: []*http.Response{
			{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("AACDATA"))},
		},
	}
	acct := &accounts.Account{
		Type:  accounts.TypeFree,
		Token: "tok",
		Fingerprint: accounts.BrowserFingerprint{
			OaiDeviceID: "tts-dev",
		},
	}
	blob, status, err := GetTTS(client, acct, "msg-1", "conv-1", "", "aac", "")
	if err != nil || status != http.StatusOK || string(blob) != "AACDATA" {
		t.Fatalf("GetTTS failed: status=%d err=%v blob=%q", status, err, string(blob))
	}
	req := client.requests[0]
	if strings.Contains(req.url, "voice=") {
		t.Fatalf("empty voice should be omitted from synthesize query: %s", req.url)
	}
	if req.headers["Accept"] != "*/*" || req.headers["Origin"] != "" {
		t.Fatalf("synthesize headers mismatch: Accept=%q Origin=%q", req.headers["Accept"], req.headers["Origin"])
	}
	if req.headers["Oai-Did"] != "tts-dev" || req.headers["Oai-Client-Session"] == "" {
		t.Fatalf("synthesize device/session headers mismatch: %+v", req.headers)
	}
}

func TestTranscribeMultipartContentTypeAndWAVExtraction(t *testing.T) {
	client := &fakeHTTPClient{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"text":"你是谁啊？"}`)),
		},
	}
	acct := &accounts.Account{Type: accounts.TypeFree, Token: "tok"}
	text, status, err := TranscribeAudio(client, acct, "", []byte("ID3fakeaudio"), "voice.mp3", "audio/mpeg", "zh")
	if err != nil || status != http.StatusOK || text != "你是谁啊？" {
		t.Fatalf("TranscribeAudio failed: text=%q status=%d err=%v", text, status, err)
	}
	if !strings.Contains(client.body, "Content-Type: audio/mpeg") {
		t.Fatalf("multipart body missing explicit audio/mpeg part Content-Type: %s", client.body)
	}
	if client.headers["Accept"] != "*/*" {
		t.Fatalf("Accept = %q, want */*", client.headers["Accept"])
	}

	// Verify WAV PCM16 stereo -> mono downmix extraction for dictation/stream
	var wav bytes.Buffer
	// 2 stereo frames: (1000, 3000) -> avg 2000; (-1000, -3000) -> avg -2000
	var pcm bytes.Buffer
	_ = binary.Write(&pcm, binary.LittleEndian, []int16{1000, 3000, -1000, -3000})
	wav.WriteString("RIFF")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(36+pcm.Len()))
	wav.WriteString("WAVEfmt ")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(16))
	_ = binary.Write(&wav, binary.LittleEndian, uint16(1))     // PCM
	_ = binary.Write(&wav, binary.LittleEndian, uint16(2))     // stereo
	_ = binary.Write(&wav, binary.LittleEndian, uint32(48000)) // 48kHz
	_ = binary.Write(&wav, binary.LittleEndian, uint32(48000*4))
	_ = binary.Write(&wav, binary.LittleEndian, uint16(4))
	_ = binary.Write(&wav, binary.LittleEndian, uint16(16))
	wav.WriteString("data")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(pcm.Len()))
	wav.Write(pcm.Bytes())

	mono, rate, ok := extractWAVPCM16Mono(wav.Bytes())
	if !ok || rate != 48000 || len(mono) != 4 {
		t.Fatalf("extractWAVPCM16Mono failed: ok=%v rate=%d len=%d", ok, rate, len(mono))
	}
	s0 := int16(binary.LittleEndian.Uint16(mono[0:2]))
	s1 := int16(binary.LittleEndian.Uint16(mono[2:4]))
	if s0 != 2000 || s1 != -2000 {
		t.Fatalf("downmix samples = (%d, %d), want (2000, -2000)", s0, s1)
	}

	wsURL := buildDictationStreamURL("attempt-1")
	if !strings.HasPrefix(wsURL, "wss://") || !strings.Contains(wsURL, "/dictation/stream?") || !strings.Contains(wsURL, "dictation_attempt_id=attempt-1") {
		t.Fatalf("unexpected dictation url: %s", wsURL)
	}
}
