# Batch JSONL format

Write one JSON object per line. Each job requires `prompt` and may override generation or output settings.

```jsonl
{"prompt":"A blue ceramic mug on white","out":"mug.png"}
{"prompt":"A red paper kite in a clear sky","model":"2.6 闪焰","size":"2K","quality":"low","n":2,"out":"kite.png"}
```

Unspecified rows use the command flags, then the saved model with automatic size and quality, one image and no transparency request. For 2.5 / 2.6 Flare and Sunburst, quality also accepts `xhigh` and `max`.

Supported fields are `prompt`, `size`, `quality`, `n`, `out`, and `model`. Bare `out` filenames are resolved under `--out-dir`. Blank lines are ignored.

Use unique output names. When `n` is greater than one, the CLI adds `-1`, `-2`, and so on before the extension. The batch command prints a JSON summary and exits nonzero if any job fails.
