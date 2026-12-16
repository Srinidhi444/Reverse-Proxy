package upstream

import "sync"

type Lease struct {
	Endpoint *Endpoint
	Permit   RequestPermit

	once    sync.Once
	release func()
}

func NewLease(endpoint *Endpoint, permit RequestPermit, release func()) *Lease {
	return &Lease{
		Endpoint: endpoint,
		Permit:   permit,
		release:  release,
	}
}

func (l *Lease) Release() {
	if l == nil {
		return
	}

	l.once.Do(func() {
		if l.release != nil {
			l.release()
		}
	})
}
