package chatgpt

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aurora-develop/GPT2api/httpclient"
	"github.com/aurora-develop/GPT2api/internal/accounts"
	"github.com/aurora-develop/GPT2api/internal/sseparser"
	chatgpt_types "github.com/aurora-develop/GPT2api/typings/chatgpt"
	officialtypes "github.com/aurora-develop/GPT2api/typings/official"
)

// ImageGenerationResult 表示一次图片生成的结果。
type ImageGenerationResult struct {
	URL     string
	B64JSON string
}

// ImageEditReference 表示已上传到 ChatGPT 文件服务的一张源图（或蒙版图）。
type ImageEditReference struct {
	FileID        string
	Width         int
	Height        int
	Size          int
	MimeType      string
	Filename      string
	OriginalGenID string
}

type fileInfo struct {
	DownloadURL string `json:"download_url"`
	Status      string `json:"status"`
	URL         string `json:"url"`
}

// imageDownloadHeaders 构造 /files/download 与图片下载请求头（对齐 2026-12-27 HAR）。
func imageDownloadHeaders(account *accounts.Account, accept string) httpclient.Headers {
	header := baseHeaderFromAccount(account)
	delete(header, "Origin")
	header.Set("Accept", accept)
	if account != nil && account.PUID != "" {
		header.Set("Cookie", "_puid="+account.PUID+";")
	}
	if account != nil && account.Token != "" {
		header.Set("Authorization", "Bearer "+account.Token)
	}
	setTeamAccountHeader(header, account)
	return header
}

// GetImageSource 并发获取图片的 Markdown 链接。
func GetImageSource(client httpclient.Client, wg *sync.WaitGroup, reqURL string, prompt string, account *accounts.Account, idx int, imgSource []string) {
	defer wg.Done()
	header := imageDownloadHeaders(account, "*/*")
	response, err := client.Request(http.MethodGet, reqURL, header, nil, nil)
	if err != nil {
		return
	}
	defer response.Body.Close()
	var file_info fileInfo
	err = json.NewDecoder(response.Body).Decode(&file_info)
	if err != nil || file_info.Status != "success" {
		return
	}
	imgSource[idx] = "[![image](" + file_info.DownloadURL + " \"" + prompt + "\")](" + file_info.DownloadURL + ")"
}

// GetImageDownloadURL 获取图片的下载 URL。
func GetImageDownloadURL(client httpclient.Client, reqURL string, account *accounts.Account) (string, error) {
	header := imageDownloadHeaders(account, "*/*")
	response, err := client.Request(http.MethodGet, reqURL, header, nil, nil)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	var info fileInfo
	if err := json.NewDecoder(response.Body).Decode(&info); err != nil {
		return "", err
	}
	if info.Status != "" && info.Status != "success" {
		return "", fmt.Errorf("image download url is not ready")
	}
	if info.DownloadURL == "" {
		info.DownloadURL = info.URL
	}
	if info.DownloadURL == "" {
		return "", fmt.Errorf("image download url is missing")
	}
	return info.DownloadURL, nil
}

// DownloadImageBytes 从 URL 下载图片的字节数据。
func DownloadImageBytes(client httpclient.Client, reqURL string, account *accounts.Account) ([]byte, error) {
	header := imageDownloadHeaders(account, "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8")
	response, err := client.Request(http.MethodGet, reqURL, header, nil, nil)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("image download failed: %s", string(body))
	}
	return body, nil
}

func addImageResult(results *[]ImageGenerationResult, seen map[string]bool, result ImageGenerationResult) {
	key := result.URL
	if key == "" {
		key = result.B64JSON
	}
	if key == "" || seen[key] {
		return
	}
	seen[key] = true
	*results = append(*results, result)
}

func stripDataImagePrefix(value string) (string, bool) {
	if !strings.HasPrefix(value, "data:image/") {
		return value, false
	}
	parts := strings.SplitN(value, ",", 2)
	if len(parts) != 2 {
		return value, false
	}
	return parts[1], true
}

func fileDownloadBaseURL() string {
	apiURL := BaseURL + "/files/"
	if FILES_REVERSE_PROXY != "" {
		apiURL = FILES_REVERSE_PROXY
	}
	return strings.TrimRight(apiURL, "/") + "/"
}

func isChatGPTFileID(fileID string) bool {
	return strings.HasPrefix(fileID, "file_") || strings.HasPrefix(fileID, "file-")
}

func assetPointerForFileID(fileID string) string {
	if strings.HasPrefix(fileID, "file_") {
		return "sediment://" + fileID
	}
	return "file-service://" + fileID
}

// buildFileDownloadURL 构造新版 /backend-api/files/download/{file_id} 查询链接（对齐 2026-12-27 HAR）。
func buildFileDownloadURL(fileID, conversationID string) string {
	q := url.Values{}
	if conversationID != "" {
		q.Set("conversation_id", conversationID)
	}
	q.Set("download_intent", "false")
	q.Set("inline", "true")
	q.Set("include_library_file_state", "true")
	return fileDownloadBaseURL() + "download/" + url.PathEscape(fileID) + "?" + q.Encode()
}

func resolveFileDownloadURL(client httpclient.Client, account *accounts.Account, fileID, conversationID string) (string, error) {
	if fileID == "" {
		return "", fmt.Errorf("empty file id")
	}
	if downloadURL, err := GetImageDownloadURL(client, buildFileDownloadURL(fileID, conversationID), account); err == nil {
		return downloadURL, nil
	}
	// 兼容旧版或反向代理路径 /files/{file_id}/download
	return GetImageDownloadURL(client, fileDownloadBaseURL()+fileID+"/download", account)
}

func appendAssetPointerResult(client httpclient.Client, account *accounts.Account, conversationID string, results *[]ImageGenerationResult, seen map[string]bool, assetPointer string) {
	if assetPointer == "" {
		return
	}
	fileID := extractFileID(assetPointer)
	if fileID == "" {
		return
	}
	downloadURL, err := resolveFileDownloadURL(client, account, fileID, conversationID)
	if err != nil {
		return
	}
	addImageResult(results, seen, ImageGenerationResult{URL: downloadURL})
}

func appendFileIDResult(client httpclient.Client, account *accounts.Account, conversationID string, results *[]ImageGenerationResult, seen map[string]bool, fileID string) {
	if fileID == "" {
		return
	}
	downloadURL, err := resolveFileDownloadURL(client, account, fileID, conversationID)
	if err != nil {
		return
	}
	addImageResult(results, seen, ImageGenerationResult{URL: downloadURL})
}

func collectImageResultsFromValue(client httpclient.Client, account *accounts.Account, conversationID string, value interface{}, results *[]ImageGenerationResult, seen map[string]bool) {
	switch item := value.(type) {
	case map[string]interface{}:
		if result, ok := item["result"].(string); ok && result != "" {
			if b64, isDataImage := stripDataImagePrefix(result); isDataImage {
				addImageResult(results, seen, ImageGenerationResult{B64JSON: b64})
			}
		}
		for _, key := range []string{"asset_pointer", "assetPointer"} {
			if assetPointer, ok := item[key].(string); ok {
				appendAssetPointerResult(client, account, conversationID, results, seen, assetPointer)
			}
		}
		for _, key := range []string{"file_id", "fileId", "id"} {
			if fileID, ok := item[key].(string); ok && isChatGPTFileID(fileID) {
				appendFileIDResult(client, account, conversationID, results, seen, fileID)
			}
		}
		for _, key := range []string{"download_url", "downloadUrl", "url"} {
			if rawURL, ok := item[key].(string); ok && strings.HasPrefix(rawURL, "http") {
				addImageResult(results, seen, ImageGenerationResult{URL: rawURL})
			}
		}
		for _, nested := range item {
			collectImageResultsFromValue(client, account, conversationID, nested, results, seen)
		}
	case []interface{}:
		for _, nested := range item {
			collectImageResultsFromValue(client, account, conversationID, nested, results, seen)
		}
	case string:
		if b64, isDataImage := stripDataImagePrefix(item); isDataImage {
			addImageResult(results, seen, ImageGenerationResult{B64JSON: b64})
		}
	}
}

// CollectImageResults 从 SSE 响应中收集图片生成结果（兼容 v1 delta-encoding 与完整 JSON 帧）。
func CollectImageResults(response *http.Response, client httpclient.Client, account *accounts.Account) ([]ImageGenerationResult, string, string, error) {
	reader := bufio.NewReader(response.Body)
	var convID string
	var results []ImageGenerationResult
	seen := make(map[string]bool)
	var textParts []string
	var patchState sseparser.PatchState

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF && line == "" {
				break
			}
			if err != io.EOF {
				return results, convID, strings.Join(textParts, ""), err
			}
		}
		for _, payload := range sseparser.DataPayloads(line) {
			if strings.HasPrefix(payload, "[DONE]") {
				return results, convID, strings.Join(textParts, ""), nil
			}
			var raw map[string]interface{}
			if json.Unmarshal([]byte(payload), &raw) == nil {
				if cid := firstConversationID(raw); cid != "" && convID == "" {
					convID = cid
				}
				collectImageResultsFromValue(client, account, convID, raw, &results, seen)
			}
			if streamEvent, ok := parseConversationEvent(payload, &patchState, "auto"); ok {
				if streamEvent.response.Error != nil {
					return results, convID, strings.Join(textParts, ""), fmt.Errorf("image generation error: %v", streamEvent.response.Error)
				}
				if streamEvent.conversationID != "" && convID == "" {
					convID = streamEvent.conversationID
				}
				originalResponse := streamEvent.response
				if originalResponse.ConversationID != "" && convID == "" {
					convID = originalResponse.ConversationID
				}
				if originalResponse.Message.Recipient != "all" {
					continue
				}
				if originalResponse.Message.Content.ContentType == "text" && len(originalResponse.Message.Content.Parts) > 0 {
					if text, ok := originalResponse.Message.Content.Parts[0].(string); ok && text != "" {
						textParts = append(textParts, text)
					}
					continue
				}
				if originalResponse.Message.Content.ContentType == "multimodal_text" {
					for _, part := range originalResponse.Message.Content.Parts {
						jsonItem, _ := json.Marshal(part)
						var dalleContent chatgpt_types.DalleContent
						if err := json.Unmarshal(jsonItem, &dalleContent); err != nil || dalleContent.AssetPointer == "" {
							continue
						}
						appendAssetPointerResult(client, account, convID, &results, seen, dalleContent.AssetPointer)
					}
				}
			}
		}
		if err == io.EOF {
			break
		}
	}
	return results, convID, strings.Join(textParts, ""), nil
}

func getConversation(client httpclient.Client, account *accounts.Account, conversationID string) (map[string]interface{}, error) {
	if conversationID == "" {
		return nil, fmt.Errorf("missing conversation id")
	}
	reqURL := BaseURL + "/conversation/" + conversationID
	response, err := client.Request(http.MethodGet, reqURL, conversationFetchHeaders(account), nil, nil)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get conversation failed: %s", string(body))
	}
	var result map[string]interface{}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func collectImageResultsFromConversation(client httpclient.Client, account *accounts.Account, conversationID string, conversation map[string]interface{}) []ImageGenerationResult {
	var results []ImageGenerationResult
	seen := make(map[string]bool)
	collectImageResultsFromValue(client, account, conversationID, conversation, &results, seen)
	return results
}

func findImageGenerationError(value interface{}) string {
	switch item := value.(type) {
	case map[string]interface{}:
		if itemType, ok := item["type"].(string); ok {
			switch itemType {
			case "content_policy_violation", "content_policy_error":
				if message, ok := item["message"].(string); ok && message != "" {
					return message
				}
				return "Image generation was rejected by the upstream content policy."
			}
		}
		if code, ok := item["code"].(string); ok && strings.Contains(strings.ToLower(code), "content_policy") {
			if message, ok := item["message"].(string); ok && message != "" {
				return message
			}
			return "Image generation was rejected by the upstream content policy."
		}
		for _, nested := range item {
			if message := findImageGenerationError(nested); message != "" {
				return message
			}
		}
	case []interface{}:
		for _, nested := range item {
			if message := findImageGenerationError(nested); message != "" {
				return message
			}
		}
	}
	return ""
}

// PollImageResults 轮询对话直到图片生成完成。
func PollImageResults(client httpclient.Client, account *accounts.Account, conversationID string, initial []ImageGenerationResult) ([]ImageGenerationResult, error) {
	if len(initial) > 0 || conversationID == "" {
		return initial, nil
	}
	var lastErr error
	for i := 0; i < 45; i++ {
		if i > 0 {
			time.Sleep(2 * time.Second)
		}
		conversation, err := getConversation(client, account, conversationID)
		if err != nil {
			lastErr = err
			continue
		}
		if message := findImageGenerationError(conversation); message != "" {
			return nil, errors.New(message)
		}
		results := collectImageResultsFromConversation(client, account, conversationID, conversation)
		if len(results) > 0 {
			return results, nil
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, nil
}

func imageSystemHints() []string {
	return []string{"picture_v2"}
}

func prepareImageConversation(client httpclient.Client, account *accounts.Account, turnStile *TurnStile, prompt, model string, state *ChatClientState) (string, error) {
	parentMessageID := "client-created-root"
	if state != nil && state.ParentMessageID != "" {
		parentMessageID = state.ParentMessageID
	}
	payload := map[string]interface{}{
		"action":                      "next",
		"fork_from_shared_post":       false,
		"parent_message_id":           parentMessageID,
		"model":                       officialtypes.ChatGPTImageModel(model),
		"client_prepare_state":        "success",
		"client_prepare_dispatch":     "debounced",
		"client_prepare_source":       "composer_editor_state",
		"client_prepare_draft_length": len([]rune(prompt)),
		"is_do_not_remember":          true,
		"timezone_offset_min":         conversationTimezoneOffset(),
		"timezone":                    conversationTimezone(),
		"browser_context":             map[string]string{"instance_id": oaiBrowserInstance},
		"system_hints":                imageSystemHints(),
		"partial_query": map[string]interface{}{
			"id":      uuid.NewString(),
			"author":  map[string]string{"role": "user"},
			"content": map[string]interface{}{"content_type": "text", "parts": []string{prompt}},
		},
		"supported_encodings":    []string{"v1"},
		"client_contextual_info": chatgpt_types.ConversationContextualInfo(state.ClientContextualInfo(), false),
		"local_function_names":   []string{"local.continue_in_work"},
	}
	bodyJSON, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	response, err := client.Request(http.MethodPost, BaseURL+"/f/conversation/prepare", imageConversationHeadersWithState(account, turnStile, "", "*/*", state), nil, bytes.NewReader(bodyJSON))
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("prepare image conversation failed: %s", string(body))
	}
	var result struct {
		ConduitToken string `json:"conduit_token"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}
	if result.ConduitToken == "" {
		return "", fmt.Errorf("missing conduit_token: %s", string(body))
	}
	return result.ConduitToken, nil
}

// GeneratePictureConversationImages 通过图片对话 API 生成图片（对齐 2026-12-27 HAR Wire 协议）。
func GeneratePictureConversationImages(client httpclient.Client, account *accounts.Account, turnStile *TurnStile, prompt, model, proxy string) ([]ImageGenerationResult, string, error) {
	return GeneratePictureConversationImagesWithEdit(client, account, turnStile, prompt, model, proxy, nil, nil)
}

// GeneratePictureConversationImagesWithReferences 携带源图引用生成图片（用于 edits/variations）。
func GeneratePictureConversationImagesWithReferences(client httpclient.Client, account *accounts.Account, turnStile *TurnStile, prompt, model, proxy string, references []ImageEditReference) ([]ImageGenerationResult, string, error) {
	return GeneratePictureConversationImagesWithEdit(client, account, turnStile, prompt, model, proxy, references, nil)
}

// GeneratePictureConversationImagesWithEdit 携带源图与可选蒙版（inpainting）生成/编辑图片，
// 对齐 2026-12-27 chatgpt.com.har 与 图片编辑请求.har。
func GeneratePictureConversationImagesWithEdit(client httpclient.Client, account *accounts.Account, turnStile *TurnStile, prompt, model, proxy string, references []ImageEditReference, mask *ImageEditReference) ([]ImageGenerationResult, string, error) {
	if proxy != "" {
		client.SetProxy(proxy)
	}
	state := NewChatClientState()
	conduitToken, err := prepareImageConversation(client, account, turnStile, prompt, model, state)
	if err != nil {
		return nil, "", err
	}

	req := chatgpt_types.NewChatGPTRequest()
	req.Model = officialtypes.ChatGPTImageModel(model)
	req.ParentMessageID = state.ParentMessageID
	req.ClientPrepareState = "success"
	req.SystemHints = imageSystemHints()
	req.ClientContextualInfo = state.ClientContextualInfo()

	if len(references) == 0 {
		req.AddMessage("user", prompt)
	} else {
		parts := make([]interface{}, 0, len(references)+1)
		attachments := make([]map[string]interface{}, 0, len(references))
		for _, ref := range references {
			if ref.FileID == "" {
				continue
			}
			part := map[string]interface{}{
				"asset_pointer": assetPointerForFileID(ref.FileID),
				"content_type":  "image_asset_pointer",
			}
			if ref.Width > 0 {
				part["width"] = ref.Width
			}
			if ref.Height > 0 {
				part["height"] = ref.Height
			}
			if ref.Size > 0 {
				part["size_bytes"] = ref.Size
			}
			parts = append(parts, part)

			attachment := map[string]interface{}{
				"id":   ref.FileID,
				"name": ref.Filename,
				"size": ref.Size,
			}
			if ref.Width > 0 {
				attachment["width"] = ref.Width
			}
			if ref.Height > 0 {
				attachment["height"] = ref.Height
			}
			attachments = append(attachments, attachment)
		}
		if prompt != "" {
			parts = append(parts, prompt)
		}

		metadata := map[string]interface{}{
			"system_hints": req.SystemHints,
		}
		if len(attachments) > 0 {
			metadata["attachments"] = attachments
		}
		if mask != nil && mask.FileID != "" && len(references) > 0 && references[0].FileID != "" {
			req.SystemHints = []string{"reason", "picture_v2"}
			metadata["system_hints"] = req.SystemHints
			op := map[string]interface{}{
				"type":             "inpainting",
				"original_file_id": references[0].FileID,
				"mask_file_id":     mask.FileID,
			}
			if references[0].OriginalGenID != "" {
				op["original_gen_id"] = references[0].OriginalGenID
			}
			metadata["dalle"] = map[string]interface{}{
				"from_client": map[string]interface{}{
					"operation": op,
				},
			}
		}
		req.AddMultimodalMessage("user", parts, metadata)
	}

	bodyJSON, err := req.MarshalWire(oaiBrowserInstance)
	if err != nil {
		return nil, "", err
	}

	response, err := client.Request(http.MethodPost, BaseURL+"/f/conversation", imageConversationHeadersWithState(account, turnStile, conduitToken, "text/event-stream", state), nil, bytes.NewReader(bodyJSON))
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		return nil, "", fmt.Errorf("image conversation failed: %s", string(body))
	}
	results, conversationID, upstreamText, err := CollectImageResults(response, client, account)
	if err != nil {
		return results, upstreamText, err
	}
	results, err = PollImageResults(client, account, conversationID, results)
	if err != nil {
		return results, upstreamText, err
	}
	return results, upstreamText, nil
}
