"""Run a local tokenizer and generate Gumbel-watermarked model output."""
# SPDX-License-Identifier: Apache-2.0
# The Philox counter layout follows the vLLM implementation in detector.go.
# SPDX-FileCopyrightText: Copyright contributors to the vLLM project

import argparse
import json
import math
import os
import struct
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.request import Request, ProxyHandler, build_opener

MODEL = "Qwen/Qwen2.5-Coder-0.5B-Instruct"
MASK = (1 << 32) - 1
CONTEXT_WIDTH = 4
TOP_K = 50
DEFAULT_PROMPT = (
    "Write a complete Python implementation of a small task scheduler, "
    "with comments, error handling and examples. Make the explanation detailed."
)


def philox(counter, key0, key1):
    for _ in range(10):
        product0 = 0xD2511F53 * counter[0]
        product1 = 0xCD9E8D57 * counter[2]
        counter = (
            (product1 >> 32) ^ counter[1] ^ key0,
            product1 & MASK,
            (product0 >> 32) ^ counter[3] ^ key1,
            product0 & MASK,
        )
        key0 = (key0 + 0x9E3779B9) & MASK
        key1 = (key1 + 0xBB67AE85) & MASK
    return counter


def uniform(key, context, token):
    """Match the detector's Philox PRF and float32 conversion."""
    key0, key1 = key & MASK, key >> 32
    state = philox((0x574D4358 ^ context[0], CONTEXT_WIDTH ^ context[1], context[2], context[3]), key0, key1)
    words = philox((token >> 2, state[0], state[1], state[2]), key0 ^ state[3], key1 ^ 0x574D544B)
    value = ((words[token & 3] >> 8) + 1) / ((1 << 24) + 1)
    return struct.unpack("f", struct.pack("f", value))[0]


class GumbelProcessor:
    """Apply Gumbel-max once for each generated context of a single sequence."""

    def __init__(self, key, prompt_length):
        self.key = key
        self.prompt_length = prompt_length
        self.seen = set()

    def __call__(self, input_ids, scores):
        start = max(self.prompt_length, input_ids.shape[1] - CONTEXT_WIDTH)
        previous = tuple(input_ids[0, start:].tolist())
        context = (MASK,) * (CONTEXT_WIDTH - len(previous)) + previous
        if context in self.seen:
            return scores
        self.seen.add(context)

        values, ids = scores[0].topk(min(TOP_K, scores.shape[-1]))
        candidates = zip(ids.tolist(), values.tolist())
        winner, _ = max(
            candidates,
            key=lambda item: item[1] - math.log(-math.log(uniform(self.key, context, item[0]))),
        )
        forced = scores.new_full(scores.shape, float("-inf"))
        forced[0, winner] = 0.0
        return forced


def load_tokenizer(args):
    from transformers import AutoTokenizer

    return AutoTokenizer.from_pretrained(args.model_path or args.model, local_files_only=args.model_path is not None)


def serve(args):
    tokenizer = load_tokenizer(args)

    class Handler(BaseHTTPRequestHandler):
        def reply(self, status, payload):
            body = json.dumps(payload).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_POST(self):
            if self.path != "/tokenize":
                return self.reply(404, {"error": "Unknown endpoint"})
            try:
                size = int(self.headers.get("Content-Length", "0"))
                if size <= 0:
                    raise ValueError("Missing request body")
                request = json.loads(self.rfile.read(size))
                if request["model"] != args.model:
                    return self.reply(404, {"error": "Unknown model"})
                prompt = request["prompt"]
                special_tokens = request.get("add_special_tokens", True)
                if not isinstance(prompt, str) or not isinstance(special_tokens, bool):
                    raise ValueError("Invalid request fields")
                ids = tokenizer.encode(prompt, add_special_tokens=special_tokens)
            except (KeyError, TypeError, ValueError):
                return self.reply(400, {"error": "Invalid tokenization request"})
            self.reply(200, {"count": len(ids), "tokens": ids})

    with ThreadingHTTPServer(("127.0.0.1", args.port), Handler) as server:
        print(f"{args.model} tokenizer: http://127.0.0.1:{args.port}/tokenize", flush=True)
        try:
            server.serve_forever()
        except KeyboardInterrupt:
            pass


def check_detection(url, text, model):
    body = json.dumps({"text": text, "model": model, "threshold": 0.01}).encode("utf-8")
    request = Request(url, data=body, headers={"Content-Type": "application/json"})
    with build_opener(ProxyHandler({})).open(request, timeout=60) as response:
        return json.load(response)


def generate(args):
    import torch
    from transformers import AutoModelForCausalLM, LogitsProcessorList

    torch.set_num_threads(args.threads)
    device = "cuda" if args.device == "auto" and torch.cuda.is_available() else args.device
    if device == "auto":
        device = "cpu"
    tokenizer = load_tokenizer(args)
    model = AutoModelForCausalLM.from_pretrained(
        args.model_path or args.model,
        local_files_only=args.model_path is not None,
        dtype=torch.float32 if device == "cpu" else "auto",
    ).to(device).eval()
    prompt = tokenizer.apply_chat_template(
        [{"role": "user", "content": args.prompt}], tokenize=False, add_generation_prompt=True
    )
    inputs = tokenizer(prompt, add_special_tokens=False, return_tensors="pt").to(device)
    prompt_length = inputs.input_ids.shape[1]
    args.output_dir.mkdir(parents=True, exist_ok=True)
    modes = ("unmarked", "marked") if args.mode == "both" else (args.mode,)
    results = []
    for mode in modes:
        torch.manual_seed(args.seed)
        processors = LogitsProcessorList([GumbelProcessor(args.key, prompt_length)]) if mode == "marked" else LogitsProcessorList()
        print(f"Generating {mode} text ({args.tokens} tokens, {device})...", flush=True)
        start = time.perf_counter()
        with torch.inference_mode():
            output = model.generate(
                **inputs,
                do_sample=True,
                temperature=1.0,
                top_k=TOP_K,
                top_p=1.0,
                repetition_penalty=1.05,
                max_new_tokens=args.tokens,
                min_new_tokens=args.tokens,
                logits_processor=processors,
            )
        generated_ids = output[0, prompt_length:].tolist()
        elapsed = time.perf_counter() - start
        text = tokenizer.decode(generated_ids, skip_special_tokens=True, clean_up_tokenization_spaces=False)
        path = args.output_dir / f"{mode}.txt"
        path.write_text(text, encoding="utf-8", newline="\n")
        result = {"mode": mode, "file": str(path), "generated_tokens": len(generated_ids), "generation_seconds": elapsed}
        if not args.no_check:
            try:
                result["detection"] = check_detection(args.detector_url, text, args.model)
            except OSError as exc:
                result["detection_error"] = str(exc)
        results.append(result)
        print(json.dumps(result, ensure_ascii=False, indent=2), flush=True)
        (args.output_dir / "results.json").write_text(json.dumps(results, ensure_ascii=False, indent=2), encoding="utf-8")
    if any("detection_error" in result for result in results):
        raise SystemExit(1)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    subcommands = parser.add_subparsers(dest="command", required=True)
    tokenizer = subcommands.add_parser("serve", help="Start the local /tokenize endpoint")
    generator = subcommands.add_parser("generate", help="Generate marked and unmarked samples")
    for command in (tokenizer, generator):
        command.add_argument("--model", default=MODEL, help="Model ID exposed by the tokenizer")
        command.add_argument("--model-path", type=Path, help="Use an already downloaded model directory offline")
    tokenizer.add_argument("--port", type=int, default=8000)
    generator.add_argument("--mode", choices=("both", "marked", "unmarked"), default="both")
    generator.add_argument("--tokens", type=int, default=640)
    generator.add_argument("--prompt", default=DEFAULT_PROMPT)
    generator.add_argument("--seed", type=int, default=123)
    generator.add_argument("--threads", type=int, default=6)
    generator.add_argument("--device", choices=("auto", "cpu", "cuda"), default="auto")
    generator.add_argument("--output-dir", type=Path, default=Path("bin/local-demo-output"))
    generator.add_argument("--detector-url", default="http://127.0.0.1:8767/api/detect")
    generator.add_argument("--no-check", action="store_true", help="Generate files without calling the detector")
    args = parser.parse_args()
    if args.command == "serve":
        serve(args)
        return
    try:
        args.key = int(os.environ["WATERMARK_KEY"])
        if not 0 <= args.key < 1 << 64:
            raise ValueError
    except (KeyError, ValueError):
        parser.error("Set WATERMARK_KEY to the same unsigned 64-bit integer as the detector")
    if args.tokens < 1 or args.threads < 1:
        generator.error("--tokens and --threads must be positive")
    generate(args)


if __name__ == "__main__":
    main()
