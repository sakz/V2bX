package limiter

import (
	"errors"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/conf"
)

var limitLock sync.Mutex
var globalLimiters atomic.Pointer[map[string]*Limiter]

func Init() {
	empty := make(map[string]*Limiter)
	globalLimiters.Store(&empty)
}

type Limiter struct {
	Tag            string
	Rules          atomic.Pointer[RuleSnapshot]
	SpeedLimit     int
	dynamicEnabled bool
	UserOnlineIP   *sync.Map                      // Key: UUID, value: {Key: Ip, value: Uid}
	OldUserOnline  atomic.Pointer[sync.Map]       // Key: Ip, value: Uid
	UUIDtoUID      atomic.Pointer[map[string]int] // Key: UUID, value: Uid
	UserLimitInfo  *sync.Map                      // Key: UUID value: UserLimitInfo
	SpeedLimiter   *sync.Map                      // key: UUID, value: *SpeedBucket
	AliveList      atomic.Pointer[map[int]int]    // Key: Uid, value: alive_ip
}

type UserLimitInfo struct {
	UID               int
	SpeedLimit        int
	DeviceLimit       int
	DynamicSpeedLimit atomic.Int64
	ExpireTime        atomic.Int64
	OverLimit         atomic.Bool
}

// SetAliveList atomically replaces the alive-ip table (copy-on-write readers).
func (l *Limiter) SetAliveList(alive map[int]int) {
	l.AliveList.Store(&alive)
}

func AddLimiter(tag string, l *conf.LimitConfig, users []panel.UserInfo, aliveList map[int]int) *Limiter {
	info := &Limiter{
		Tag:            tag,
		SpeedLimit:     l.SpeedLimit,
		dynamicEnabled: l.EnableDynamicSpeedLimit && l.DynamicSpeedLimitConfig.Valid(),
		UserOnlineIP:   new(sync.Map),
		UserLimitInfo:  new(sync.Map),
		SpeedLimiter:   new(sync.Map),
	}
	info.SetAliveList(aliveList)
	info.OldUserOnline.Store(new(sync.Map))
	uuidmap := make(map[string]int, len(users))
	for i := range users {
		uuidmap[users[i].Uuid] = users[i].Id
		userLimit := &UserLimitInfo{
			UID: users[i].Id,
		}
		if users[i].SpeedLimit != 0 {
			userLimit.SpeedLimit = users[i].SpeedLimit
		}
		if users[i].DeviceLimit != 0 {
			userLimit.DeviceLimit = users[i].DeviceLimit
		}
		info.UserLimitInfo.Store(users[i].Uuid, userLimit)
	}
	info.UUIDtoUID.Store(&uuidmap)

	limitLock.Lock()
	cur := globalLimiters.Load()
	nextCap := 1
	if cur != nil {
		nextCap = len(*cur) + 1
	}
	next := make(map[string]*Limiter, nextCap)
	if cur != nil {
		maps.Copy(next, *cur)
	}
	next[tag] = info
	globalLimiters.Store(&next)
	limitLock.Unlock()
	return info
}

func GetLimiter(tag string) (info *Limiter, err error) {
	m := globalLimiters.Load()
	if m == nil {
		return nil, errors.New("not found")
	}
	info, ok := (*m)[tag]
	if !ok {
		return nil, errors.New("not found")
	}
	return info, nil
}

func DeleteLimiter(tag string) {
	limitLock.Lock()
	cur := globalLimiters.Load()
	if cur != nil {
		next := make(map[string]*Limiter, len(*cur))
		maps.Copy(next, *cur)
		delete(next, tag)
		globalLimiters.Store(&next)
	}
	limitLock.Unlock()
}

// cleanUserKey extracts the UUID from a key that may be formatted as "tag|uuid".
// UUIDs never contain '|', while the tag may, so cut at the last separator.
func cleanUserKey(key string) string {
	if i := strings.LastIndex(key, "|"); i >= 0 {
		return key[i+1:]
	}
	return key
}

// carriedDynamic preserves an active dynamic speed limit when a user is
// deleted and re-added in the same update batch (i.e. their static limits
// changed).
type carriedDynamic struct {
	limit      int64
	expireUnix int64
}

func (l *Limiter) UpdateUser(tag string, added []panel.UserInfo, deleted []panel.UserInfo) {
	addedUUIDs := make(map[string]struct{}, len(added))
	for i := range added {
		addedUUIDs[added[i].Uuid] = struct{}{}
	}
	// carried keeps active dynamic limits of re-added users alive; it is only
	// needed when a batch can contain both deletes and adds.
	var carried map[string]carriedDynamic
	if len(added) > 0 && len(deleted) > 0 {
		carried = make(map[string]carriedDynamic, len(added))
	}
	for i := range deleted {
		uuid := deleted[i].Uuid
		if carried != nil {
			if v, ok := l.UserLimitInfo.Load(uuid); ok {
				u := v.(*UserLimitInfo)
				d := u.DynamicSpeedLimit.Load()
				exp := u.ExpireTime.Load()
				if d > 0 && exp > time.Now().Unix() {
					carried[uuid] = carriedDynamic{limit: d, expireUnix: exp}
				}
			}
		}
		l.UserLimitInfo.Delete(uuid)
		l.UserOnlineIP.Delete(uuid)
		if _, reAdded := addedUUIDs[uuid]; !reAdded {
			l.SpeedLimiter.Delete(uuid)
		}
	}
	if len(added) > 0 || len(deleted) > 0 {
		if old := l.UUIDtoUID.Load(); old != nil {
			// Publish one immutable snapshot for the entire update batch.
			nm := make(map[string]int, len(*old)+len(added))
			maps.Copy(nm, *old)
			for _, u := range deleted {
				delete(nm, u.Uuid)
			}
			for _, u := range added {
				nm[u.Uuid] = u.Id
			}
			l.UUIDtoUID.Store(&nm)
		}
	}
	if len(deleted) > 0 {
		if a := l.AliveList.Load(); a != nil {
			na := make(map[int]int, len(*a))
			maps.Copy(na, *a)
			for i := range deleted {
				delete(na, deleted[i].Id)
			}
			l.AliveList.Store(&na)
		}
	}
	if len(added) > 0 {
		for i := range added {
			userLimit := &UserLimitInfo{
				UID: added[i].Id,
			}
			if added[i].SpeedLimit != 0 {
				userLimit.SpeedLimit = added[i].SpeedLimit
			}
			if added[i].DeviceLimit != 0 {
				userLimit.DeviceLimit = added[i].DeviceLimit
			}
			if st, ok := carried[added[i].Uuid]; ok {
				userLimit.DynamicSpeedLimit.Store(st.limit)
				userLimit.ExpireTime.Store(st.expireUnix)
			}
			l.UserLimitInfo.Store(added[i].Uuid, userLimit)
			// Refresh the rate of connections that already hold a bucket.
			if v, ok := l.SpeedLimiter.Load(added[i].Uuid); ok {
				bucket := v.(*SpeedBucket)
				bucket.SetStatic(mbpsToBytes(determineSpeedLimit(l.SpeedLimit, userLimit.SpeedLimit)))
				if st, ok := carried[added[i].Uuid]; ok {
					bucket.SetDynamic(mbpsToBytes(int(st.limit)), time.Unix(st.expireUnix, 0))
				}
			}
		}
	}
}

func (l *Limiter) UpdateDynamicSpeedLimit(tag, uuid string, limit int, expire time.Time) error {
	key := cleanUserKey(uuid)
	v, ok := l.UserLimitInfo.Load(key)
	if !ok {
		return errors.New("not found")
	}
	u := v.(*UserLimitInfo)
	u.DynamicSpeedLimit.Store(int64(limit))
	if limit > 0 && !expire.IsZero() && expire.After(time.Now()) {
		u.ExpireTime.Store(expire.Unix())
	} else {
		u.ExpireTime.Store(0)
	}

	dynamicLimit := mbpsToBytes(limit)
	if v, ok := l.SpeedLimiter.Load(key); ok {
		v.(*SpeedBucket).SetDynamic(dynamicLimit, expire)
		return nil
	}
	bucket := newSpeedBucket(mbpsToBytes(determineSpeedLimit(l.SpeedLimit, u.SpeedLimit)))
	bucket.SetDynamic(dynamicLimit, expire)
	actual, loaded := l.SpeedLimiter.LoadOrStore(key, bucket)
	if loaded {
		actual.(*SpeedBucket).SetDynamic(dynamicLimit, expire)
	}
	return nil
}

// GetSpeedBucket returns the refreshable speed bucket for a user. It returns
// nil when the user has no limit and dynamic speed limit is disabled.
func (l *Limiter) GetSpeedBucket(uuid string) *SpeedBucket {
	key := cleanUserKey(uuid)
	// Hot path: the bucket pointer is stable for the user's lifetime (rate
	// changes mutate it in place and user deletion removes it), so a hit can
	// return without touching the user record.
	if v, ok := l.SpeedLimiter.Load(key); ok {
		return v.(*SpeedBucket)
	}
	v, ok := l.UserLimitInfo.Load(key)
	if !ok {
		return nil
	}
	staticLimit, dynamicLimit, expire := l.userSpeedLimits(v.(*UserLimitInfo))
	if staticLimit == 0 && dynamicLimit == 0 && !l.dynamicEnabled {
		return nil
	}
	bucket := newSpeedBucket(staticLimit)
	if dynamicLimit > 0 {
		bucket.SetDynamic(dynamicLimit, expire)
	}
	actual, loaded := l.SpeedLimiter.LoadOrStore(key, bucket)
	if loaded {
		return actual.(*SpeedBucket)
	}
	// UpdateUser stores the new record before it looks for a bucket, so if the
	// record was replaced after it was read above, the refresh missed this
	// bucket. Re-derive once from the current record to avoid pinning the old
	// rate.
	if cur, ok := l.UserLimitInfo.Load(key); ok && cur != v {
		staticLimit, dynamicLimit, expire = l.userSpeedLimits(cur.(*UserLimitInfo))
		bucket.SetStatic(staticLimit)
		bucket.SetDynamic(dynamicLimit, expire)
	}
	return bucket
}

// userSpeedLimits resolves the static and dynamic limits in bytes per second.
// Expired dynamic limits are cleared from the user record.
func (l *Limiter) userSpeedLimits(u *UserLimitInfo) (staticLimit, dynamicLimit int64, expire time.Time) {
	static := determineSpeedLimit(l.SpeedLimit, u.SpeedLimit)
	expireUnix := u.ExpireTime.Load()
	if expireUnix != 0 {
		if expireUnix <= time.Now().Unix() {
			// Only clear the expiry with CAS so a concurrent renewal is kept.
			u.ExpireTime.CompareAndSwap(expireUnix, 0)
		} else if d := int(u.DynamicSpeedLimit.Load()); d > 0 {
			dynamicLimit = mbpsToBytes(d)
			expire = time.Unix(expireUnix, 0)
		} else {
			u.ExpireTime.CompareAndSwap(expireUnix, 0)
		}
	}
	return mbpsToBytes(static), dynamicLimit, expire
}

func mbpsToBytes(limit int) int64 {
	if limit <= 0 {
		return 0
	}
	return int64(limit) * 1000000 / 8
}

func (l *Limiter) CheckLimit(taguuid string, ip string, isTcp bool, noSSUDP bool) (Bucket *SpeedBucket, Reject bool) {
	// check if ipv4 mapped ipv6
	ip = strings.TrimPrefix(ip, "::ffff:")
	userKey := cleanUserKey(taguuid)

	// Snapshot the previous online table once so lookups stay consistent
	// even if GetOnlineDevice swaps it concurrently.
	oldOnline := l.OldUserOnline.Load()

	deviceLimit := 0
	var uid int
	if v, ok := l.UserLimitInfo.Load(userKey); ok {
		u := v.(*UserLimitInfo)
		deviceLimit = u.DeviceLimit
		uid = u.UID
	} else {
		return nil, true
	}
	if noSSUDP {
		var aliveIp int
		if alive := l.AliveList.Load(); alive != nil {
			aliveIp = (*alive)[uid]
		}
		// Store online user for device limit
		v, loaded := l.UserOnlineIP.Load(userKey)
		if !loaded {
			newipMap := new(sync.Map)
			newipMap.Store(ip, uid)
			v, loaded = l.UserOnlineIP.LoadOrStore(userKey, newipMap)
		}
		if loaded {
			oldipMap := v.(*sync.Map)
			// If this is a new ip
			_, knownIP := oldipMap.Load(ip)
			if !knownIP {
				_, knownIP = oldipMap.LoadOrStore(ip, uid)
			}
			if !knownIP {
				if v, loaded := oldOnline.Load(ip); loaded {
					if v.(int) == uid {
						oldOnline.Delete(ip)
					}
				} else if deviceLimit > 0 {
					if deviceLimit <= aliveIp {
						oldipMap.Delete(ip)
						return nil, true
					}
				}
			}
		} else if v, ok := oldOnline.Load(ip); ok {
			if v.(int) == uid {
				oldOnline.Delete(ip)
			}
		} else {
			if deviceLimit > 0 {
				if deviceLimit <= aliveIp {
					l.UserOnlineIP.Delete(userKey)
					return nil, true
				}
			}
		}
	}

	return l.GetSpeedBucket(userKey), false
}

func (l *Limiter) GetOnlineDevice() (*[]panel.OnlineUser, error) {
	var onlineUser []panel.OnlineUser
	newOld := new(sync.Map)
	l.UserOnlineIP.Range(func(key, value interface{}) bool {
		userKey := key.(string)
		ipMap := value.(*sync.Map)
		ipMap.Range(func(key, value interface{}) bool {
			uid := value.(int)
			ip := key.(string)
			newOld.Store(ip, uid)
			onlineUser = append(onlineUser, panel.OnlineUser{UID: uid, IP: ip})
			return true
		})
		l.UserOnlineIP.Delete(userKey) // Reset online device
		return true
	})
	l.OldUserOnline.Store(newOld)

	return &onlineUser, nil
}

type UserIpList struct {
	Uid    int      `json:"Uid"`
	IpList []string `json:"Ips"`
}
