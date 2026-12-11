package main

import (
	"context"
	"log/slog"
)

// dataAttrKey is the key of the attribute produced by logging.Data.
const dataAttrKey = "data"

// noDataHandler is a slog.Handler that removes the attributes with network data from the records before passing
// them to the wrapped handler.
//
// Sessions of the networking package attach the data of every message to the records about the operation of
// the network stack. Logging of network data is controlled by a separate flag and is done by connections, so
// the data is removed from the records of sessions.
type noDataHandler struct {
	h slog.Handler
}

func (n noDataHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return n.h.Enabled(ctx, level)
}

func (n noDataHandler) Handle(ctx context.Context, r slog.Record) error {
	hasData := false
	r.Attrs(func(a slog.Attr) bool {
		hasData = a.Key == dataAttrKey
		return !hasData
	})
	if !hasData {
		return n.h.Handle(ctx, r)
	}
	nr := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != dataAttrKey {
			nr.AddAttrs(a)
		}
		return true
	})
	return n.h.Handle(ctx, nr)
}

func (n noDataHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return noDataHandler{h: n.h.WithAttrs(attrs)}
}

func (n noDataHandler) WithGroup(name string) slog.Handler {
	return noDataHandler{h: n.h.WithGroup(name)}
}
