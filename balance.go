/*
 * Copyright (c) 2026 Huawei Technologies Co., Ltd.
 * All rights reserved.
 *
 * Licensed under the The MIT License (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 * https://opensource.org/license/mit
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package pq

import (
	"math/rand"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Connection-level load balance modes (aligned with the openGauss JDBC autoBalance parameter).
const (
	autoBalanceOff        = "off"
	autoBalanceRoundRobin = "roundrobin"
	autoBalanceShuffle    = "shuffle"
	autoBalanceLeastConn  = "leastconn"
)

// Global round-robin counter, shared by all connections in roundrobin mode.
var roundRobinCounter uint64

// Active connection counters for leastconn mode, key = "host:port".
// Process-wide, shared across all connection pools.
var leastConnCounts sync.Map // map[string]*int64

func lbAddrKey(host string, port uint16) string {
	return net.JoinHostPort(host, strconv.Itoa(int(port)))
}

func incLeastConn(fc *FallbackConfig) {
	if fc == nil {
		return
	}
	key := lbAddrKey(fc.Host, fc.Port)
	v, _ := leastConnCounts.LoadOrStore(key, new(int64))
	atomic.AddInt64(v.(*int64), 1)
}

func decLeastConn(fc *FallbackConfig) {
	if fc == nil {
		return
	}
	key := lbAddrKey(fc.Host, fc.Port)
	if v, ok := leastConnCounts.Load(key); ok {
		atomic.AddInt64(v.(*int64), -1)
	}
}

func getLeastConn(fc *FallbackConfig) int64 {
	key := lbAddrKey(fc.Host, fc.Port)
	if v, ok := leastConnCounts.Load(key); ok {
		return atomic.LoadInt64(v.(*int64))
	}
	return 0
}

// applyAutoBalance reorders hosts according to the mode before connection attempts.
// It returns the reordered slice (modified in place; fallbackConfigs is rebuilt on every connect).
func applyAutoBalance(mode string, configs []*FallbackConfig) []*FallbackConfig {
	if len(configs) <= 1 {
		return configs
	}

	switch {
	case mode == autoBalanceRoundRobin:
		start := atomic.AddUint64(&roundRobinCounter, 1) % uint64(len(configs))
		if start > 0 {
			configs = append(configs[start:], configs[:start]...)
		}
	case mode == autoBalanceShuffle:
		rand.Shuffle(len(configs), func(i, j int) {
			configs[i], configs[j] = configs[j], configs[i]
		})
	case mode == autoBalanceLeastConn:
		sort.SliceStable(configs, func(i, j int) bool {
			return getLeastConn(configs[i]) < getLeastConn(configs[j])
		})
	case strings.HasPrefix(mode, "priority"):
		// priority[n]: the first n nodes are preferred and polled in turn, the rest serve as failover fallbacks.
		n := parsePriorityN(mode)
		if n > 0 && n < len(configs) {
			start := atomic.AddUint64(&roundRobinCounter, 1) % uint64(n)
			// copy to avoid clobbering the underlying array shared with configs (the fallback hosts would be overwritten)
			preferred := append([]*FallbackConfig(nil), configs[:n]...)
			if start > 0 {
				preferred = append(preferred[start:], preferred[:start]...)
			}
			configs = append(preferred, configs[n:]...)
		}
	}

	return configs
}

// parsePriorityN parses the number in "priority[2]" or "priority2" form.
func parsePriorityN(mode string) int {
	s := strings.TrimPrefix(mode, "priority")
	s = strings.Trim(s, "[]")
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
