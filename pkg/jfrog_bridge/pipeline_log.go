package jfrog_bridge

import (
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// pipelineLogOption adds an optional field to a partner pipeline log line.
type pipelineLogOption func(*zerolog.Event)

func pipelineLogStr(key, val string) pipelineLogOption {
	return func(e *zerolog.Event) {
		e.Str(key, val)
	}
}

// logPartnerPipeline emits a Debug log for a pipeline step. The message
// should describe the upcoming action (fetch, upload, verify, etc.).
func logPartnerPipeline(partner string, rem Remediation, msg string, opts ...pipelineLogOption) {
	e := log.Debug().Str("partner", partner).Str("gav", gavKey(rem))
	for _, opt := range opts {
		opt(e)
	}
	e.Msg(msg)
}
