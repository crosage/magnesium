package handlers

import "sync/atomic"

type atomicBool struct {
	value int32
}

func (b *atomicBool) CompareAndSwap(oldValue bool, newValue bool) bool {
	return atomic.CompareAndSwapInt32(
		&b.value,
		boolToInt32(oldValue),
		boolToInt32(newValue),
	)
}

func (b *atomicBool) Store(value bool) {
	atomic.StoreInt32(&b.value, boolToInt32(value))
}

func (b *atomicBool) Load() bool {
	return atomic.LoadInt32(&b.value) != 0
}

func boolToInt32(value bool) int32 {
	if value {
		return 1
	}
	return 0
}
