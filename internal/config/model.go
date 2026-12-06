package config

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"claude_bot/internal/util"

	"github.com/fsnotify/fsnotify"
	"github.com/joho/godotenv"
)

var modelIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/@:+-]*$`)

var modelKeys = map[string]string{
	LLMProviderClaude: "ANTHROPIC_DEFAULT_MODEL",
	LLMProviderGemini: "GEMINI_MODEL",
	LLMProviderOpenAI: "OPENAI_MODEL",
}

func (c *Config) ModelID() string {
	switch c.LLMProvider {
	case LLMProviderClaude:
		return c.AnthropicModel
	case LLMProviderGemini:
		return c.GeminiModel
	case LLMProviderOpenAI:
		return c.OpenAIModel
	}
	return ""
}

type ModelSource struct {
	instance  string
	common    string
	overrides map[string]string
}

func NewModelSource(envPath string, processOverrides bool) (*ModelSource, error) {
	if envPath == "" {
		return nil, errors.New("個別環境設定ファイルを指定してください")
	}
	instance, err := filepath.Abs(envPath)
	if err != nil {
		return nil, err
	}
	common, err := util.GetFilePath(".env")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		common, err = filepath.Abs(common)
		if err != nil {
			return nil, err
		}
	}
	source := &ModelSource{instance: instance, common: common}
	if processOverrides {
		source.overrides = make(map[string]string)
		for _, key := range []string{"LLM_PROVIDER", "ANTHROPIC_DEFAULT_MODEL", "GEMINI_MODEL", "OPENAI_MODEL"} {
			if value, present := os.LookupEnv(key); present {
				source.overrides[key] = value
			}
		}
	}
	return source, nil
}

func readModelEnvironment(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	values, err := godotenv.UnmarshalBytes(data)
	if err != nil {
		return nil, fmt.Errorf("環境設定ファイルを解析できません (%s)", path)
	}
	return values, nil
}

func (s *ModelSource) values() (map[string]string, error) {
	values := make(map[string]string)
	if s.common != "" && s.common != s.instance {
		common, err := readModelEnvironment(s.common)
		if err != nil {
			return nil, err
		}
		maps.Copy(values, common)
	}
	instance, err := readModelEnvironment(s.instance)
	if err != nil {
		return nil, err
	}
	maps.Copy(values, instance)
	maps.Copy(values, s.overrides)
	return values, nil
}

func (s *ModelSource) Read() (provider, modelID string, err error) {
	values, err := s.values()
	if err != nil {
		return "", "", err
	}
	provider = values["LLM_PROVIDER"]
	key, ok := modelKeys[provider]
	if !ok {
		return "", "", errors.New("LLM_PROVIDER が未設定か未対応です")
	}
	modelID = values[key]
	if !modelIDPattern.MatchString(modelID) {
		return "", "", fmt.Errorf("%s に有効なモデルIDを指定してください", key)
	}
	return provider, modelID, nil
}

func (s *ModelSource) Set(provider, modelID string) error {
	key, ok := modelKeys[provider]
	if !ok || !modelIDPattern.MatchString(modelID) {
		return errors.New("プロバイダーまたはモデルIDが不正です")
	}
	values, err := s.values()
	if err != nil {
		return err
	}
	if values["LLM_PROVIDER"] != provider {
		return errors.New("同期元と同期先の LLM_PROVIDER が一致しません")
	}
	info, err := os.Lstat(s.instance)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("モデル同期先には通常ファイルを指定してください")
	}

	data, err := os.ReadFile(s.instance)
	if err != nil {
		return err
	}
	before, err := godotenv.UnmarshalBytes(data)
	if err != nil {
		return errors.New("同期先の環境設定ファイルを解析できません")
	}
	if before[key] == modelID {
		return nil
	}

	assignment := regexp.MustCompile(`^[\t ]*(?:export[\t ]+)?` + key + `[\t ]*[:=]`)
	lines := strings.SplitAfter(string(data), "\n")
	match := -1
	for i, line := range lines {
		if !assignment.MatchString(line) {
			continue
		}
		if match != -1 {
			return fmt.Errorf("%s が複数行に定義されています", key)
		}
		match = i
	}
	value := key + "=" + modelID + "\n"
	if match >= 0 {
		lines[match] = value
	} else {
		if len(data) > 0 && data[len(data)-1] != '\n' {
			value = "\n" + value
		}
		lines = append(lines, value)
	}
	updated := strings.Join(lines, "")
	after, err := godotenv.Unmarshal(updated)
	before[key] = modelID
	if err != nil || !maps.Equal(before, after) {
		return fmt.Errorf("%s だけを安全に更新できません", key)
	}
	return util.WriteFileAtomically(s.instance, []byte(updated))
}

func (s *ModelSource) Watch(ctx context.Context, provider, modelID string, apply func(string)) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	dirs := make(map[string]bool)
	for _, path := range []string{s.instance, s.common} {
		dir := filepath.Dir(path)
		if path == "" || dirs[dir] {
			continue
		}
		if err := watcher.Add(dir); err != nil {
			watcher.Close()
			return err
		}
		dirs[dir] = true
	}
	go func() {
		defer watcher.Close()
		reload := func() {
			nextProvider, nextID, err := s.Read()
			if err != nil {
				log.Printf("モデル再読込失敗: %v", err)
				return
			}
			if nextProvider != provider {
				log.Print("モデル再読込失敗: LLM_PROVIDER の変更には再起動が必要です")
				return
			}
			if nextID != modelID {
				log.Printf("モデル変更: %s → %s", modelID, nextID)
				apply(nextID)
				modelID = nextID
			}
		}
		reload()
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				path := filepath.Clean(event.Name)
				if (path == s.instance || path == s.common) && (event.Has(fsnotify.Write) || event.Has(fsnotify.Create) || event.Has(fsnotify.Rename)) {
					timer.Reset(100 * time.Millisecond)
				}
			case <-timer.C:
				reload()
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				log.Printf("モデルファイル監視エラー: %v", err)
			}
		}
	}()
	return nil
}
