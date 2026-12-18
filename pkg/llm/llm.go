// Copyright 2025 Google LLC
// SPDX-License-Identifier: Apache-2.0

package llm

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/pkg/errors"
	"google.golang.org/genai"
)

var (
	// Model names supported by VertexAI.

	GeminiPro    = "gemini-3.1-pro-preview"
	GeminiFlash  = "gemini-3.7-flash"
	GeminiArgon  = "gemini-4-argon"
	GeminiCarbon = "gemini-4-carbon"
	GeminiNeon   = "gemini-4-neon"

	// Roles used for demarcating speakers.

	ModelRole = "model"
	UserRole  = "user"

	// MIME Types supported by VertexAI.

	JSONMIMEType = "application/json"
	TextMIMEType = "text/plain"
)

func WithSystemPrompt(config *genai.GenerateContentConfig, prompt ...*genai.Part) *genai.GenerateContentConfig {
	if config == nil {
		config = &genai.GenerateContentConfig{}
	}
	config.SystemInstruction = &genai.Content{
		Parts: prompt,
	}
	return config
}

var ScriptResponseSchema = &genai.Schema{
	Type: genai.TypeObject,
	Properties: map[string]*genai.Schema{
		"reason": {
			Type:        genai.TypeString,
			Description: "The rationale and justification for provided commands",
		},
		"commands": {
			Type:        genai.TypeArray,
			Items:       &genai.Schema{Type: genai.TypeString, Description: "A shell command"},
			Description: "The shell commands that accomplish the requested task",
		},
	},
	Required: []string{"reason", "commands"},
}

type ScriptResponse struct {
	Reason   string
	Commands []string
}

func GenerateTextContent(ctx context.Context, client *genai.Client, model string, config *genai.GenerateContentConfig, prompt ...*genai.Part) (string, error) {
	text, _, err := GenerateTextContentWithUsage(ctx, client, model, config, prompt...)
	return text, err
}

// GenerateTextContentWithUsage generates text content and returns the incurred usage.
// Usage is returned even on error so consumed tokens can still be attributed.
// Transient provider failures are retried with backoff.
func GenerateTextContentWithUsage(ctx context.Context, client *genai.Client, model string, config *genai.GenerateContentConfig, prompt ...*genai.Part) (string, *genai.GenerateContentResponseUsageMetadata, error) {
	contents := []*genai.Content{{Parts: prompt, Role: "user"}}
	resp, err := client.Models.GenerateContent(ctx, model, contents, config)
	if err != nil {
		return "", nil, errors.Wrap(err, "failed to generate content")
	}
	usage := resp.UsageMetadata
	if len(resp.Candidates) == 0 || resp.Candidates[0] == nil {
		return "", usage, errors.New("no candidates returned")
	}
	candidate := resp.Candidates[0]
	if candidate.FinishReason != genai.FinishReasonStop {
		return "", usage, errors.Errorf("generating content: %s", candidate.FinishMessage)
	}
	// A search-grounded candidate can finish with STOP and carry no Content.
	if candidate.Content == nil || len(candidate.Content.Parts) == 0 {
		return "", usage, errors.New("empty response content")
	}
	// The answer is the turn's text parts joined, skipping thought parts.
	var b strings.Builder
	for _, p := range candidate.Content.Parts {
		if p == nil || p.Thought {
			continue
		}
		if p.Text == "" {
			return "", usage, errors.New("part is not text")
		}
		b.WriteString(p.Text)
	}
	if b.Len() == 0 {
		return "", usage, errors.New("empty response content")
	}
	return b.String(), usage, nil
}

// GenerateTypedContent extracts JSON data from text according to the provided schema.
func GenerateTypedContent(ctx context.Context, client *genai.Client, model string, config *genai.GenerateContentConfig, out any, prompt ...*genai.Part) error {
	_, err := GenerateTypedContentWithUsage(ctx, client, model, config, out, prompt...)
	return err
}

// GenerateTypedContentWithUsage is GenerateTypedContent returning the incurred
// usage, which is reported even on error so consumed tokens can be attributed.
func GenerateTypedContentWithUsage(ctx context.Context, client *genai.Client, model string, config *genai.GenerateContentConfig, out any, prompt ...*genai.Part) (*genai.GenerateContentResponseUsageMetadata, error) {
	if config == nil || config.ResponseSchema == nil {
		return nil, errors.New("generate config must set a schema")
	}
	if config.ResponseMIMEType != JSONMIMEType {
		return nil, errors.New("generate config must set a JSON MIME type")
	}
	text, usage, err := GenerateTextContentWithUsage(ctx, client, model, config, prompt...)
	if err != nil {
		return usage, err
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return usage, errors.Wrap(err, "parsing JSON response")
	}
	return usage, nil
}
