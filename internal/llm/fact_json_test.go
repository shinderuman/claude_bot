package llm

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"claude_bot/internal/llm/provider"
	"claude_bot/internal/model"
	"claude_bot/internal/prompts"
)

func TestGenerateJSONRecoversFactsWhenOrdinaryResponseIsIncomplete(t *testing.T) {
	const diagnostic = `[{"key":"complete","value":"保つ本文"},{"key":"cut","value":"途中`
	const incomplete = "```json\n" + `[{"key":"cut","value":"最後まで生成されなかった`
	for _, tc := range []struct {
		name, diagnostic, normal, wantKey string
	}{
		{"use complete diagnostic fact", diagnostic, incomplete, "complete"},
		{"prefer valid ordinary response", diagnostic, `[{"key":"normal","value":"通常生成"}]`, "normal"},
		{"ignore empty diagnostic fact", `[{"key":" ","value":"empty"},{"key":"cut`, incomplete, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &structuredProviderMock{
				structured: tc.diagnostic, content: tc.normal, structuredErr: provider.ErrMalformedFunctionCall,
			}
			var facts []model.Fact
			err := structuredTestClient(p).GenerateJSON(t.Context(), nil, prompts.Messages.System.FactExtraction, 100, "ファクトアーカイブ", &facts)
			if p.structuredCalls != 1 || p.contentCalls != 1 {
				t.Fatalf("requests = %d structured, %d text", p.structuredCalls, p.contentCalls)
			}
			if tc.wantKey == "" {
				if err == nil || !strings.HasSuffix(err.Error(), "\nJSON: "+tc.normal) || len(facts) != 0 {
					t.Fatalf("facts = %+v, error = %v", facts, err)
				}
				return
			}
			if err != nil || len(facts) != 1 || facts[0].Key != tc.wantKey {
				t.Fatalf("facts = %+v, error = %v, want %q", facts, err, tc.wantKey)
			}
			if tc.wantKey == "complete" && facts[0].Value != "保つ本文" {
				t.Fatalf("restored value = %q", facts[0].Value)
			}
		})
	}
}

func TestGenerateExtractedFactsRepairsLoggedResponses(t *testing.T) {
	first := model.Fact{Target: "__general__", TargetUserName: "example.com", Key: "knowledge", Value: "本文，句読点"}
	second := model.Fact{Target: "__general__", TargetUserName: "example.com", Key: "news", Value: "二番目の事実"}
	const firstJSON = `{"target":"__general__","target_username":"example.com","key":"knowledge","value":"本文，句読点"}`
	const secondJSON = `{"target":"__general__","target_username":"example.com","key":"news","value":"二番目の事実"}`
	const emptyMarker = `{"key":"none","target":"codexdroid","target_username":"星凪エイル🔭","value":""}`
	for _, tc := range []struct {
		name, input string
		want        []model.Fact
	}{
		{"full-width separator", "[" + firstJSON + "，" + secondJSON + "]", []model.Fact{first, second}},
		{"missing key quote", "[" + firstJSON + "," + strings.Replace(secondJSON, `"target"`, `target"`, 1) + "]", []model.Fact{first, second}},
		{"extra opening quote and closing brace", "[" + firstJSON + ",\"" + secondJSON + ",{}}]", []model.Fact{first, second}},
		{"category used as property", `[{"target":"mesugakiroid","target_username":"暁月ギガナ","attribute":"健康優良児"}]`,
			[]model.Fact{{Target: "mesugakiroid", TargetUserName: "暁月ギガナ", Key: "attribute", Value: "健康優良児"}}},
		{"multiple and repeated categories", `[{"target":"mesugakiroid","target_username":"暁月ギガナ","attribute":"健康優良児","preference":"紅茶","attribute":"負けず嫌い"}]`,
			[]model.Fact{
				{Target: "mesugakiroid", TargetUserName: "暁月ギガナ", Key: "attribute", Value: "健康優良児"},
				{Target: "mesugakiroid", TargetUserName: "暁月ギガナ", Key: "preference", Value: "紅茶"},
				{Target: "mesugakiroid", TargetUserName: "暁月ギガナ", Key: "attribute", Value: "負けず嫌い"},
			}},
		{"unknown category", `[{"target":"mesugakiroid","unknown":"健康優良児"}]`, nil},
		{"unrelated fields with a category", `[{"date":"2023-07-15","location":"Tokyo","description":"New tech conference announced"}]`, nil},
		{"nonstring category", `[{"target":"mesugakiroid","attribute":["健康優良児"]}]`, nil},
		{"incomplete key and value", `[{"target":"mesugakiroid","key":"other","attribute":"健康優良児"}]`, nil},
		{"valid key and value", `[{"target":"__general__","target_username":"example.com","key":"knowledge","value":"本文，句読点","attribute":"無関係"}]`, []model.Fact{first}},
		{"empty fact marker", "[" + emptyMarker + "]", []model.Fact{}},
		{"empty marker alongside a fact", "[" + emptyMarker + "," + firstJSON + "]", []model.Fact{first}},
		{"empty marker alongside invalid item", "[" + emptyMarker + `,{"key":"attribute"}]`, nil},
		{"none key without value", `[{"key":"none","target":"codexdroid"}]`, nil},
		{"empty value with a different key", `[{"key":"attribute","value":""}]`, nil},
		{"empty marker with unrelated content", `[{"key":"none","value":"","attribute":"生真面目"}]`, nil},
		{"null display name", `[{"target":"ご主人様","target_username":null,"key":"preference","value":"サッカーが好き"}]`,
			[]model.Fact{{Target: "ご主人様", Key: "preference", Value: "サッカーが好き"}}},
		{"null display name with repeated categories", `[{"target":"user@example.com","target_username":null,"attribute":"生真面目","attribute":"努力家"}]`,
			[]model.Fact{{Target: "user@example.com", Key: "attribute", Value: "生真面目"}, {Target: "user@example.com", Key: "attribute", Value: "努力家"}}},
		{"numeric display name", `[{"target":"user@example.com","target_username":123,"key":"preference","value":"紅茶"}]`, nil},
		{"null fact value", `[{"target":"user@example.com","key":"preference","value":null}]`, nil},
		{"empty response", "", nil},
		{"incomplete array", "[", nil},
		{"string containing incomplete JSON and explanation", `"[{\"key\":\"experience\",\"value\":\"Javaの経験を抽出しました。以下がその結果です。[]"`, nil},
		{"unrelated object", `{"events":[{"date":"2023-07-15","location":"Tokyo","description":"New tech conference announced"}]}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &structuredProviderMock{textOnly: true, content: tc.input}
			var got []model.Fact
			err := structuredTestClient(p).GenerateExtractedFacts(t.Context(), nil, 1024, "ファクト抽出", &got)
			if tc.want == nil {
				if !errors.Is(err, provider.ErrInvalidStructuredOutput) || len(got) != 0 {
					t.Fatalf("facts = %+v, error = %v, want invalid structured output", got, err)
				}
			} else if err != nil || got == nil || !slices.Equal(got, tc.want) {
				t.Fatalf("facts = %+v, error = %v, want %+v", got, err, tc.want)
			}
			if p.contentCalls != 1 || p.structuredCalls != 0 {
				t.Fatalf("requests = %d text, %d structured", p.contentCalls, p.structuredCalls)
			}
		})
	}
}

func TestGenerateJSONRepairsFactRecords(t *testing.T) {
	first := model.Fact{Target: "testbot", TargetUserName: "メイド", Key: "attribute", Value: "生真面目"}
	second := model.Fact{Target: "testbot", TargetUserName: "メイド", Key: "attribute", Value: "努力家"}
	ordinary := model.Fact{Target: "other", Key: "preference", Value: "紅茶"}
	const ordinaryJSON = `{"target":"other","key":"preference","value":"紅茶"}`
	const group = `{"target":"testbot","target_username":"メイド","facts":[{"key":"attribute","value":"生真面目"},{"key":"attribute","value":"努力家"}]}`
	const metadataOnly = `{"author":"System\",author_username:"}`
	for _, tc := range []struct {
		name, input string
		want        []model.Fact
	}{
		{"grouped facts", "[" + group + "]", []model.Fact{first, second}},
		{"mixed records", "[" + ordinaryJSON + "," + group + "]", []model.Fact{ordinary, first, second}},
		{"metadata-only final item", "[" + ordinaryJSON + "," + metadataOnly + "]", []model.Fact{ordinary}},
		{"metadata-only item without complete facts", "[" + metadataOnly + "]", nil},
		{"metadata-only middle item", "[" + ordinaryJSON + "," + metadataOnly + "," + ordinaryJSON + "]", nil},
		{"final item missing key", "[" + ordinaryJSON + `,{"value":"別の事実"}]`, nil},
		{"final item with direct category", "[" + ordinaryJSON + `,{"attribute":"別の事実"}]`, nil},
		{"incomplete child", `[{"target":"testbot","facts":[{"key":"attribute","value":"生真面目"},{"key":"attribute"}]}]`, nil},
		{"conflicting target", `[{"target":"testbot","facts":[{"target":"other","key":"attribute","value":"生真面目"}]}]`, nil},
		{"truncated group", `[{"target":"testbot","facts":[{"key":"attribute","value":"生真面目"},{"key":"attribute","value":"途中`, nil},
		{"truncated consolidation", `[{"profile":"メイド","attribute":"生真面目","attribute":"努力家","occupation":"途中`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &structuredProviderMock{textOnly: true, content: tc.input}
			var got []model.Fact
			err := structuredTestClient(p).GenerateJSON(t.Context(), nil, prompts.Messages.System.FactExtraction, 2048, "ファクトアーカイブ", &got)
			if tc.want == nil {
				if !errors.Is(err, provider.ErrInvalidStructuredOutput) || len(got) != 0 {
					t.Fatalf("facts = %+v, error = %v, want invalid structured output", got, err)
				}
			} else if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("facts = %+v, error = %v, want %+v", got, err, tc.want)
			}
			if p.contentCalls != 1 || p.structuredCalls != 0 {
				t.Fatalf("requests = %d text, %d structured", p.contentCalls, p.structuredCalls)
			}
		})
	}
}
