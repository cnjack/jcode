package web

import (
	"crypto/rand"
	"encoding/json"
	"net/url"
	"strconv"
)

// Bounded per live conversation. A new stream identifier on eviction or
// restart prevents a cursor from a different incarnation hiding a gap.
type eventHistory struct {
	stream string
	last   uint64
	bytes  int
	frames [][]byte
}

func (b *WSBroker) history(id string) *eventHistory {
	if h := b.histories[id]; h != nil {
		return h
	}
	if b.histories == nil {
		b.histories = map[string]*eventHistory{}
	}
	if len(b.histories) >= maxLiveEngines {
		for old := range b.histories {
			delete(b.histories, old)
			break
		}
	}
	h := &eventHistory{stream: rand.Text()}
	b.histories[id] = h
	return h
}

func (b *WSBroker) forget(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.histories, id)
}

func (h *eventHistory) encode(event WSEvent) ([]byte, error) {
	event.Stream = h.stream
	event.Seq = h.last + 1
	data, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	h.last++
	h.frames = append(h.frames, data)
	h.bytes += len(data)
	for len(h.frames) > 160 || h.bytes > 256<<10 {
		h.bytes -= len(h.frames[0])
		h.frames[0] = nil
		h.frames = h.frames[1:]
	}
	return data, nil
}

// Replay and live registration share the broker lock. No event can slip
// between the last frame of replay and the first frame on the live channel.
func (b *WSBroker) replay(client *WSClient, q url.Values) {
	id := q.Get("resume")
	if id == "" {
		return
	}
	h := b.histories[id]
	after, err := strconv.ParseUint(q.Get("after"), 10, 64)
	if err != nil || h == nil || h.stream != q.Get("stream") || after > h.last || h.last-after > uint64(len(h.frames)) {
		msg := WSEvent{TaskID: id, Type: "replay_gap"}
		if h != nil {
			msg.Stream = h.stream
			msg.Seq = h.last
		}
		data, _ := json.Marshal(msg)
		client.send(data)
		return
	}
	for _, frame := range h.frames[len(h.frames)-int(h.last-after):] {
		client.send(frame)
	}
}
