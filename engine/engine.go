// Package engine 封装 sherpa-onnx 离线 TTS 引擎
package engine

import (
	"fmt"
	"os"

	"github.com/k2-fsa/sherpa-onnx-go/sherpa_onnx"
)

// Engine TTS 引擎
type Engine struct {
	tts       *sherpa_onnx.OfflineTts
	modelDir  string
	sampleRate int
	numSpeakers int
}

// Config 引擎配置
type Config struct {
	ModelDir  string  // 模型目录路径
	NumThreads int    // 推理线程数
	RuleFsts  string  // 规则 FST 路径（可选）
}

// New 创建并初始化 TTS 引擎
func New(cfg Config) (*Engine, error) {
	vitsCfg := sherpa_onnx.OfflineTtsVitsModelConfig{
		Model:       cfg.ModelDir + "/model.onnx",
		Lexicon:     cfg.ModelDir + "/lexicon.txt",
		Tokens:      cfg.ModelDir + "/tokens.txt",
		NoiseScale:  0.667,
		NoiseScaleW: 0.8,
		LengthScale: 1.0,
	}

	ttsCfg := sherpa_onnx.OfflineTtsConfig{
		Model: sherpa_onnx.OfflineTtsModelConfig{
			Vits:       vitsCfg,
			NumThreads: cfg.NumThreads,
		},
		MaxNumSentences: 2,
	}

	// 自动检测 Rule FST 文件
	ruleFsts := findRuleFsts(cfg.ModelDir)
	if ruleFsts != "" {
		ttsCfg.RuleFsts = ruleFsts
	}

	tts := sherpa_onnx.NewOfflineTts(&ttsCfg)
	if tts == nil {
		return nil, fmt.Errorf("TTS 引擎初始化失败，请检查模型路径: %s", cfg.ModelDir)
	}

	return &Engine{
		tts:         tts,
		modelDir:    cfg.ModelDir,
		sampleRate:  tts.SampleRate(),
		numSpeakers: tts.NumSpeakers(),
	}, nil
}

func findRuleFsts(modelDir string) string {
	// 只返回实际存在的 fst 文件，避免 sherpa-onnx 报错
	fsts := []string{"date.fst", "number.fst", "phone.fst", "new_heteronym.fst"}
	var found []string
	for _, f := range fsts {
		p := modelDir + "/" + f
		if _, err := os.Stat(p); err == nil {
			found = append(found, p)
		}
	}
	out := ""
	for i, p := range found {
		if i > 0 {
			out += ","
		}
		out += p
	}
	return out
}

// Info 返回引擎信息
func (e *Engine) Info() string {
	return fmt.Sprintf("✅ TTS 引擎 | 采样率=%dHz | 说话人=%d | 模型=%s",
		e.sampleRate, e.numSpeakers, e.modelDir)
}

// SampleRate 采样率
func (e *Engine) SampleRate() int { return e.sampleRate }

// NumSpeakers 说话人数
func (e *Engine) NumSpeakers() int { return e.numSpeakers }

// Close 释放资源
func (e *Engine) Close() {
	if e.tts != nil {
		sherpa_onnx.DeleteOfflineTts(e.tts)
		e.tts = nil
	}
}

// Synthesize 合成单句，返回 PCM 音频数据和采样率
// speed: 1.0 正常，<1 加速，>1 减速
// sid:   说话人 ID（0 到 NumSpeakers-1）
func (e *Engine) Synthesize(text string, sid int, speed float32) (*Audio, error) {
	if text == "" {
		return nil, fmt.Errorf("空文本")
	}

	if sid < 0 {
		sid = 0
	}
	if sid >= e.numSpeakers {
		sid = 0
	}

	// LengthScale 反向映射：用户说 speed=1.2 加速 → LengthScale=0.83
	lengthScale := 1.0 / speed
	if lengthScale < 0.3 {
		lengthScale = 0.3
	}
	if lengthScale > 3.0 {
		lengthScale = 3.0
	}

	audio := e.tts.Generate(text, sid, lengthScale)
	if audio == nil || len(audio.Samples) == 0 {
		return nil, fmt.Errorf("合成失败: %q", text)
	}

	duration := float64(len(audio.Samples)) / float64(audio.SampleRate)

	return &Audio{
		Samples:    audio.Samples,
		SampleRate: audio.SampleRate,
		Duration:   duration,
	}, nil
}

// SynthesizeToFile 合成并直接保存为 WAV
func (e *Engine) SynthesizeToFile(text string, sid int, speed float32, outPath string) error {
	audio, err := e.Synthesize(text, sid, speed)
	if err != nil {
		return err
	}
	// 用 sherpa-onnx 内置的 Save
	gen := &sherpa_onnx.GeneratedAudio{
		Samples:    audio.Samples,
		SampleRate: audio.SampleRate,
	}
	if !gen.Save(outPath) {
		return fmt.Errorf("保存 WAV 失败: %s", outPath)
	}
	return nil
}

// Audio 合成结果
type Audio struct {
	Samples    []float32
	SampleRate int
	Duration   float64 // 秒
}
