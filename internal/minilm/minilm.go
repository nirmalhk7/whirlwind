package minilm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	ModelID          = "all-MiniLM-L6-v2"
	vectorDimensions = 384
	maxBatch         = 32
	maxTextBytes     = 32 * 1024
	maxRequestBytes  = 1 << 20
	maxReplyBytes    = 4 << 20
	maxModelBytes    = 512 << 20
	maxTokenizerSize = 8 << 20
	runnerTimeout    = 60 * time.Second
)

const (
	modelSHA256      = "6fd5d72fe4589f189f8ebc006442dbb529bb7ce38f8082112682524616046452"
	vocabularySHA256 = "be50c3628f2bf5bb5e3a7f17b1f74611b2561a3a27eeab05e5aa30f411572037"
)

type runnerConfig struct {
	modelDir      string
	pythonPath    string
	modelHash     string
	tokenizerHash string
	timeout       time.Duration
}

// Embed returns locally computed, normalized 384-dimensional MiniLM vectors.
// It requires the operator-installed model and never contacts a remote service.
func Embed(ctx context.Context, texts []string) ([][]float64, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("locate local MiniLM model: %w", err)
	}
	dir := filepath.Join(home, ".whirlwind", "models", ModelID)
	return embedWithConfig(ctx, texts, runnerConfig{
		modelDir:      dir,
		pythonPath:    filepath.Join(dir, "venv", "bin", "python"),
		modelHash:     modelSHA256,
		tokenizerHash: vocabularySHA256,
		timeout:       runnerTimeout,
	})
}

func embedWithConfig(ctx context.Context, texts []string, config runnerConfig) ([][]float64, error) {
	if err := validateTexts(texts); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, errors.New("MiniLM context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := verifyArtifacts(config); err != nil {
		return nil, err
	}
	request, err := json.Marshal(struct {
		Texts []string `json:"texts"`
	}{texts})
	if err != nil {
		return nil, fmt.Errorf("encode MiniLM request: %w", err)
	}
	if len(request) > maxRequestBytes {
		return nil, errors.New("MiniLM request exceeds size limit")
	}
	timeout := config.timeout
	if timeout <= 0 || timeout > runnerTimeout {
		timeout = runnerTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	command := exec.CommandContext(runCtx, config.pythonPath, "-I", "-B", "-c", pythonRunner)
	command.Dir = config.modelDir
	command.WaitDelay = 2 * time.Second
	command.Env = []string{
		"PATH=" + filepath.Dir(config.pythonPath),
		"HOME=" + config.modelDir,
		"PYTHONNOUSERSITE=1",
		"PYTHONDONTWRITEBYTECODE=1",
		"HF_HUB_OFFLINE=1",
		"TRANSFORMERS_OFFLINE=1",
		"OMP_NUM_THREADS=1",
		"OPENBLAS_NUM_THREADS=1",
	}
	command.Stdin = bytes.NewReader(request)
	stdout, stderr := &limitedBuffer{limit: maxReplyBytes}, &limitedBuffer{limit: 16 * 1024}
	command.Stdout, command.Stderr = stdout, stderr
	if err := command.Run(); err != nil {
		if runCtx.Err() != nil {
			return nil, runCtx.Err()
		}
		return nil, fmt.Errorf("local MiniLM runner failed: %w", err)
	}
	return decodeVectors(stdout.Bytes(), len(texts))
}

func validateTexts(texts []string) error {
	if len(texts) == 0 || len(texts) > maxBatch {
		return fmt.Errorf("MiniLM batch must contain 1 to %d texts", maxBatch)
	}
	requestSize := 16
	for _, text := range texts {
		if !utf8.ValidString(text) || strings.TrimSpace(text) == "" {
			return errors.New("MiniLM text must be non-empty UTF-8")
		}
		if len(text) > maxTextBytes {
			return fmt.Errorf("MiniLM text exceeds %d-byte limit", maxTextBytes)
		}
		requestSize += len(text) + 8
	}
	if requestSize > maxRequestBytes {
		return errors.New("MiniLM request exceeds size limit")
	}
	return nil
}

func verifyArtifacts(config runnerConfig) error {
	if !filepath.IsAbs(config.modelDir) || !filepath.IsAbs(config.pythonPath) {
		return errors.New("local MiniLM paths must be absolute")
	}
	for _, artifact := range []struct {
		name string
		sum  string
		max  int64
	}{
		{name: "model.onnx", sum: config.modelHash, max: maxModelBytes},
		{name: "tokenizer.json", sum: config.tokenizerHash, max: maxTokenizerSize},
	} {
		if err := verifyFile(filepath.Join(config.modelDir, artifact.name), artifact.sum, artifact.max); err != nil {
			return fmt.Errorf("verify local MiniLM %s: %w", artifact.name, err)
		}
	}
	python, err := os.Stat(config.pythonPath)
	if err != nil {
		return fmt.Errorf("local MiniLM Python runtime unavailable: %w", err)
	}
	if !python.Mode().IsRegular() || python.Mode().Perm()&0111 == 0 {
		return errors.New("local MiniLM Python runtime is not executable")
	}
	return nil
}

func verifyFile(path, expected string, maximum int64) (resultErr error) {
	if len(expected) != sha256.Size*2 {
		return errors.New("expected digest is invalid")
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return errors.New("expected digest is invalid")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maximum {
		return errors.New("artifact is not a regular file within size limit")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() {
		resultErr = errors.Join(resultErr, file.Close())
	}()
	info, err = file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maximum {
		return errors.New("artifact is not a regular file within size limit")
	}
	hash := sha256.New()
	count, err := io.Copy(hash, io.LimitReader(file, maximum+1))
	if err != nil {
		return err
	}
	if count != info.Size() || count > maximum || hex.EncodeToString(hash.Sum(nil)) != expected {
		return errors.New("artifact digest mismatch")
	}
	return nil
}

type vectorReply struct {
	Vectors [][]float64 `json:"vectors"`
}

func decodeVectors(raw []byte, count int) ([][]float64, error) {
	if len(raw) == 0 || len(raw) > maxReplyBytes {
		return nil, errors.New("MiniLM response exceeds size limit")
	}
	var reply vectorReply
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&reply); err != nil {
		return nil, fmt.Errorf("decode local MiniLM response: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("local MiniLM response contains trailing data")
	}
	if len(reply.Vectors) != count {
		return nil, errors.New("local MiniLM response count mismatch")
	}
	for _, vector := range reply.Vectors {
		if err := validateVector(vector); err != nil {
			return nil, err
		}
	}
	return reply.Vectors, nil
}

func validateVector(vector []float64) error {
	if len(vector) != vectorDimensions {
		return errors.New("local MiniLM vector dimension mismatch")
	}
	var norm float64
	for _, value := range vector {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return errors.New("local MiniLM vector contains non-finite value")
		}
		norm += value * value
	}
	if norm == 0 || math.IsInf(norm, 0) || math.Abs(norm-1) > 1e-3 {
		return errors.New("local MiniLM vector is not L2-normalized")
	}
	return nil
}

const pythonRunner = `import json, sys
import numpy as np
import onnxruntime as ort
import tokenizers

if np.__version__ != "2.3.5" or ort.__version__ != "1.23.2" or tokenizers.__version__ != "0.22.1":
    raise RuntimeError("local MiniLM runtime package versions do not match")
with open("tokenizer.json", "r", encoding="utf-8") as source:
    tokenizer = tokenizers.Tokenizer.from_str(source.read())
tokenizer.enable_truncation(max_length=256)
tokenizer.enable_padding(pad_id=tokenizer.token_to_id("[PAD]"), pad_token="[PAD]")
payload = json.loads(sys.stdin.read())
texts = payload.get("texts")
if not isinstance(texts, list) or not texts or len(texts) > 32:
    raise RuntimeError("invalid local MiniLM batch")
encoded = tokenizer.encode_batch(texts)
ids = np.asarray([item.ids for item in encoded], dtype=np.int64)
mask = np.asarray([item.attention_mask for item in encoded], dtype=np.float32)
session = ort.InferenceSession("model.onnx", providers=["CPUExecutionProvider"])
names = {item.name for item in session.get_inputs()}
inputs = {"input_ids": ids, "attention_mask": mask.astype(np.int64)}
if "token_type_ids" in names:
    inputs["token_type_ids"] = np.asarray([item.type_ids for item in encoded], dtype=np.int64)
hidden = session.run(None, {name: value for name, value in inputs.items() if name in names})[0]
if hidden.ndim != 3 or hidden.shape[0] != len(texts) or hidden.shape[2] != 384:
    raise RuntimeError("unexpected local MiniLM model output shape")
weights = mask[:, :, None]
pooled = (hidden.astype(np.float32) * weights).sum(axis=1) / np.maximum(weights.sum(axis=1), 1.0)
norms = np.linalg.norm(pooled, axis=1, keepdims=True)
if np.any(~np.isfinite(pooled)) or np.any(norms == 0):
    raise RuntimeError("invalid local MiniLM model output")
vectors = pooled / norms
json.dump({"vectors": vectors.astype(float).tolist()}, sys.stdout, allow_nan=False, separators=(",", ":"))
`

type limitedBuffer struct {
	data  bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	if len(data) > b.limit-b.data.Len() {
		return 0, errors.New("local MiniLM process output limit exceeded")
	}
	return b.data.Write(data)
}

func (b *limitedBuffer) Bytes() []byte {
	return b.data.Bytes()
}
