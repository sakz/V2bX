package hy2

import (
	"sync"

	"github.com/InazumaV/V2bX/common/counter"
	"github.com/InazumaV/V2bX/limiter"
	"github.com/apernet/hysteria/core/v2/server"
	"go.uber.org/zap"
)

var _ server.TrafficLogger = (*HookServer)(nil)

type HookServer struct {
	Tag                   string
	logger                *zap.Logger
	Counter               sync.Map
	ReportMinTrafficBytes int64
}

func (h *HookServer) TraceStream(stream server.HyStream, stats *server.StreamStats) {
}

func (h *HookServer) UntraceStream(stream server.HyStream) {
}

func (h *HookServer) LogTraffic(id string, tx, rx uint64) (ok bool) {
	limiterinfo, err := limiter.GetLimiter(h.Tag)
	if err != nil {
		h.logger.Error("Get limiter error", zap.String("tag", h.Tag), zap.Error(err))
		return false
	}

	userLimit, ok := limiterinfo.UserLimitInfo.Load(id)
	if ok {
		userlimitInfo := userLimit.(*limiter.UserLimitInfo)
		if userlimitInfo.OverLimit.Swap(false) {
			return false
		}
	}

	// Apply the user speed limit to both TCP and UDP traffic.
	if bucket := limiterinfo.GetSpeedBucket(id); bucket != nil {
		if n := int64(tx) + int64(rx); n > 0 {
			bucket.Wait(n)
		}
	}

	var c interface{}
	if val, ok := h.Counter.Load(h.Tag); ok {
		c = val
	} else {
		newC := counter.NewTrafficCounter()
		actual, _ := h.Counter.LoadOrStore(h.Tag, newC)
		c = actual
	}

	if tc, ok := c.(*counter.TrafficCounter); ok {
		tc.AddBoth(id, int64(rx), int64(tx))
		return true
	}

	return false
}

func (s *HookServer) LogOnlineState(id string, online bool) {
}
