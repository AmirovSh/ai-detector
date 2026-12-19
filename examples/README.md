# Local watermark demo

This example runs the complete detection flow on your computer. It uses the public [Qwen2.5-Coder-0.5B-Instruct](https://huggingface.co/Qwen/Qwen2.5-Coder-0.5B-Instruct) model, a local HTTP tokenizer implementing vLLM's `/tokenize` contract, and the Go detector in this repository. The Python generator implements the same Gumbel/Philox configuration as the detector.

The demo needs Python 3.11 or newer, Go as specified in [go.mod](../go.mod), and enough memory for the model. The first run downloads the public tokenizer and model weights from Hugging Face. Subsequent runs can use the cached files. CUDA is used automatically when available, otherwise generation runs on CPU. The Go service itself has no Python dependencies.

## 1. Install the demo dependencies

Open a terminal in the root of the repository.

**Linux or macOS**

```bash
python3 -m venv .venv
.venv/bin/python -m pip install -r examples/requirements.txt
```

**Windows PowerShell**

```powershell
python -m venv .venv
.\.venv\Scripts\python.exe -m pip install -r examples/requirements.txt
```

## 2. Start the local tokenizer

Keep this terminal running.

Linux or macOS:

```bash
.venv/bin/python examples/local_demo.py serve
```

Windows:

```powershell
.\.venv\Scripts\python.exe examples/local_demo.py serve
```

The tokenizer listens at `http://127.0.0.1:8000/tokenize` and serves the default model ID `Qwen/Qwen2.5-Coder-0.5B-Instruct`.

## 3. Start the Go detector

Open another terminal in the repository root and set the test key to `42`.

Linux or macOS:

```bash
export VLLM_TOKENIZE_URL=http://127.0.0.1:8000/tokenize
export VLLM_TOKENIZE_MODEL=Qwen/Qwen2.5-Coder-0.5B-Instruct
export WATERMARK_KEY=42
go run . -local
```

Windows:

```powershell
$env:VLLM_TOKENIZE_URL = 'http://127.0.0.1:8000/tokenize'
$env:VLLM_TOKENIZE_MODEL = 'Qwen/Qwen2.5-Coder-0.5B-Instruct'
$env:WATERMARK_KEY = '42'
go run . -local
```

Open [http://127.0.0.1:8767](http://127.0.0.1:8767). The model should be available in the model picker.

## 4. Generate and detect two samples

In a third terminal set the same key for generation. The generator uses the same prompt, seed and token limit for both samples, and applies Gumbel-max sampling to the marked sample. Each sample is submitted to `/api/detect` automatically.

Linux or macOS:

```bash
export WATERMARK_KEY=42
.venv/bin/python examples/local_demo.py generate
```

Windows:

```powershell
$env:WATERMARK_KEY = '42'
.\.venv\Scripts\python.exe examples/local_demo.py generate
```

By default each sample contains 640 generated tokens. The files are saved to `bin/local-demo-output/unmarked.txt` and `bin/local-demo-output/marked.txt`, and their scores are saved to `bin/local-demo-output/results.json`. Paste or upload either generated file in the web interface to repeat the detection.

Check `is_watermarked` and `p_value` in the JSON result. The marked sample should typically have a smaller p-value. At the default threshold of `0.01`, a p-value at or below `0.01` is reported as a detected watermark. Detection is statistical, so individual results depend on the model, sampling, generated text and length. Increase `--tokens` (for example to `1024`) when a longer sample is needed.

One local CPU run with key `42`, seed `123` and the default prompt produced the following results.

| Sample | Generated tokens | Detected text tokens | p-value | Watermark detected |
| --- | ---: | ---: | ---: | --- |
| Unmarked | 640 | 640 | 0.8843 | No |
| Marked | 640 | 637 | 3.23 × 10⁻⁴⁷ | Yes |

The detector tokenizes the decoded text again, so its token count may differ from the generation token count.

### Optional parameters

| Option | Purpose |
| --- | --- |
| `--model-path PATH` | Use existing local model files without a download. Supply it to both `serve` and `generate`. |
| `--model ID` | Use another compatible model ID. Configure the same ID on the detector. |
| `--port PORT` | Tokenizer port for `serve`. Update `VLLM_TOKENIZE_URL` accordingly. |
| `--tokens NUMBER` | Generated token count. |
| `--mode marked` or `--mode unmarked` | Generate just one sample. |
| `--prompt TEXT` | Change the generation prompt. |
| `--device cpu` or `--device cuda` | Select the generation device. |
| `--threads NUMBER` | CPU thread count (default 6). |
| `--detector-url URL` | Use a different detector endpoint. |
| `--no-check` | Generate the sample files without submitting them to the detector. |

The generator uses `WATERMARK_KEY`, Gumbel-max with the Philox PRF, a context width of four, and one score per distinct generated context. The demonstration uses a fixed test key and is intended for local verification. The Python PRF is covered by a compatibility test against the detector's existing reference vectors.

Stop the two servers with Ctrl+C when finished.
