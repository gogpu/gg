//go:build !nogpu && !rust && !(js && wasm)

package gpu

// queuePollReportsCompletion reports whether Queue.Poll returns a real
// completion horizon on the active backend. The native backends (Vulkan,
// DX12, Metal, GLES, software, noop) track per-submission completion; the
// Rust binding and the browser do not (see queue_completion_unsupported.go).
const queuePollReportsCompletion = true
