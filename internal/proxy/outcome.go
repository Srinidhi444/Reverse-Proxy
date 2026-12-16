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

func (o Outcome) IsFailure() bool {
	switch o {
	case OutcomeUpstream5xx, OutcomeConnectionFailure, OutcomeTimeout:
		return true
	default:
		return false
	}
}
