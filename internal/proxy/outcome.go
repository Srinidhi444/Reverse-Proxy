package proxy

type Outcome uint8

const (
	OutcomeUnknown Outcome = iota
	OutcomeSuccess
	OutcomeUpstream5xx
	OutcomeConnectionFailure
	OutcomeTimeout
	OutcomeClientCanceled
)

func (o Outcome) String() string {
	switch o {
	case OutcomeSuccess:
		return "success"
	case OutcomeUpstream5xx:
		return "upstream_5xx"
	case OutcomeConnectionFailure:
		return "connection_failure"
	case OutcomeTimeout:
		return "timeout"
	case OutcomeClientCanceled:
		return "client_cancellation"
	default:
		return "unknown"
	}
}

func (o Outcome) IsFailure() bool {
	switch o {
	case OutcomeUpstream5xx, OutcomeConnectionFailure, OutcomeTimeout:
		return true
	default:
		return false
	}
}
