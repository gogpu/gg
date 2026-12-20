# IME Check Example

Interactive inspector for IME (input method editor) events: it shows committed
text, preedit text and cursor/selection state as you compose on a
[gogpu](https://github.com/gogpu/gogpu) window drawn with
[gg](https://github.com/gogpu/gg).

**Requirements:** Go 1.27 or newer

## Run

```bash
go run .
```

Switch to a Japanese or Chinese input source and type. Enter commits, Escape
cancels, Backspace deletes, Tab toggles editor focus (disabling and re-enabling
IME). `GOGPU_IME_TRACE=1` adds the native IME trace.

## Requirements

This example builds against the gg, gogpu and gpucontext versions pinned in
[`go.mod`](go.mod).

## Origin

Moved from `gogpu/examples/ime-check`; added with the macOS IME work by @lkmavi
in [gogpu#560](https://github.com/gogpu/gogpu/pull/560).
