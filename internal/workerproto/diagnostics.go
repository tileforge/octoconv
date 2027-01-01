package workerproto

// WorkerObserver receives committed failures only. No request data, message,
// worker identity, job ID or attempt credentials are passed to the callback.
type WorkerObserver func(engine, capability, reason string)

// SetWorkerObserver installs an optional observer before serving requests.
func (h *Handler) SetWorkerObserver(observe WorkerObserver) { h.observe = observe }

// Existing workers use engine_error for both infrastructure failures and bad
// input. Recognize only exact operational markers emitted by the bundled
// workers. Never infer a cause from substrings in converter output.
func failureReason(capability, code, message string) string {
	if code != "engine_error" {
		return ""
	}
	// The protocol-only workers differentiate file transfers from a
	// failed conversion ("convert") with these two fixed tokens.
	if (capability == ImagePDFCapability || capability == DocParseCapability) && (message == "input" || message == "output") {
		return "transfer_failed"
	}
	switch message {
	case "assignment", "capability":
		return "assignment_rejected"
	case "engine sandbox could not be established":
		return "sandbox_unavailable"
	case "origin_rejected", "status 500", "status 502", "status 503", "status 504":
		return "transfer_failed"
	}
	return ""
}
