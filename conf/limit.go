package conf

type LimitConfig struct {
	EnableRealtime          bool                     `json:"EnableRealtime"`
	SpeedLimit              int                      `json:"SpeedLimit"`
	IPLimit                 int                      `json:"DeviceLimit"`
	ConnLimit               int                      `json:"ConnLimit"`
	EnableIpRecorder        bool                     `json:"EnableIpRecorder"`
	IpRecorderConfig        *IpReportConfig          `json:"IpRecorderConfig"`
	EnableDynamicSpeedLimit bool                     `json:"EnableDynamicSpeedLimit"`
	DynamicSpeedLimitConfig *DynamicSpeedLimitConfig `json:"DynamicSpeedLimitConfig"`
}

type RecorderConfig struct {
	Url     string `json:"Url"`
	Token   string `json:"Token"`
	Timeout int    `json:"Timeout"`
}

type RedisConfig struct {
	Address  string `json:"Address"`
	Password string `json:"Password"`
	Db       int    `json:"Db"`
	Expiry   int    `json:"Expiry"`
}

type IpReportConfig struct {
	Periodic       int             `json:"Periodic"`
	Type           string          `json:"Type"`
	RecorderConfig *RecorderConfig `json:"RecorderConfig"`
	RedisConfig    *RedisConfig    `json:"RedisConfig"`
	EnableIpSync   bool            `json:"EnableIpSync"`
}

type DynamicSpeedLimitConfig struct {
	// Periodic is the traffic window length in seconds. Traffic counters are
	// sampled when user traffic is reported to the panel (PushInterval), so
	// windows are only meaningful when Periodic >= PushInterval; otherwise the
	// threshold effectively applies per report interval.
	Periodic int `json:"Periodic"`
	// Traffic is the trigger threshold in bytes per window.
	Traffic int64 `json:"Traffic"`
	// SpeedLimit is the temporary limit in Mbps.
	SpeedLimit int `json:"SpeedLimit"`
	// ExpireTime is how long the temporary limit lasts, in minutes.
	ExpireTime int `json:"ExpireTime"`
}

// Valid reports whether the dynamic speed limit settings can be used.
func (c *DynamicSpeedLimitConfig) Valid() bool {
	return c != nil && c.Periodic > 0 && c.Traffic > 0 && c.SpeedLimit > 0 && c.ExpireTime > 0
}
