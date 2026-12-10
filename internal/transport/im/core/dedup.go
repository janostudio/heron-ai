package core

import (
	"sync"
	"time"
)

// defaultDedupTTL 是入站幂等键的保留时长。
//
// 平台的重复投递发生在秒级到小时级：飞书重推间隔为 15 秒 / 5 分钟 / 1 小时 / 6 小时，
// 企微回调在网络异常时会重发同一个 msgid。保留 6 小时以上会占内存却几乎没有收益，
// 因此按分钟级保留并依赖平台不重复投递同一事件太多次。
const defaultDedupTTL = 30 * time.Minute

// Dedup 记录已处理的入站事件键，避免同一条消息触发两轮。
//
// 平台侧是"至少一次"语义，去重是正确性要求而不是优化。
type Dedup struct {
	mu        sync.Mutex
	ttl       time.Duration
	seen      map[string]time.Time
	lastSweep time.Time
}

// NewDedup 构造去重表；ttl <= 0 时使用默认值。
func NewDedup(ttl time.Duration) *Dedup {
	if ttl <= 0 {
		ttl = defaultDedupTTL
	}
	return &Dedup{ttl: ttl, seen: make(map[string]time.Time)}
}

// Seen 报告该键是否已处理过；首次出现返回 false 并记录。
//
// 空键视为"平台没有提供幂等键"，不做去重（返回 false 且不记录），
// 否则所有消息会共享同一个空键而被全部丢弃。
func (d *Dedup) Seen(key string) bool {
	if key == "" {
		return false
	}
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweepLocked(now)
	if _, ok := d.seen[key]; ok {
		return true
	}
	d.seen[key] = now
	return false
}

// sweepLocked 每分钟清理一次过期项，避免长跑进程内存无界增长。
func (d *Dedup) sweepLocked(now time.Time) {
	if now.Sub(d.lastSweep) < time.Minute {
		return
	}
	d.lastSweep = now
	cutoff := now.Add(-d.ttl)
	for k, at := range d.seen {
		if at.Before(cutoff) {
			delete(d.seen, k)
		}
	}
}
