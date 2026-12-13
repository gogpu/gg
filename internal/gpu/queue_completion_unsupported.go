//go:build !nogpu && (rust || (js && wasm))

package gpu

// queuePollReportsCompletion is false on the Rust binding and in the browser:
// wgpu-native does not expose per-submission completion on the queue and the
// browser polls the GPU automatically, so Queue.Poll returns 0 unconditionally
// (wgpu v0.35.6 queue_rust.go and queue_browser.go). A Poll-gated drain would
// never advance there; drainCompleted falls back to the frame-boundary
// free-all, which is safe because FreeCommandBuffer is a no-op in both
// bindings (device_rust.go, device_browser.go).
const queuePollReportsCompletion = false
