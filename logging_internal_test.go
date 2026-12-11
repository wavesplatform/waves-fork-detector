package main

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wavesplatform/gowaves/pkg/logging"
)

func TestNetworkLoggersData(t *testing.T) {
	for _, test := range []struct {
		name                       string
		logNetwork, logNetworkData bool
		stack, data                bool // Expected presence of the records.
	}{
		{name: "nothing", logNetwork: false, logNetworkData: false, stack: false, data: false},
		{name: "stack only", logNetwork: true, logNetworkData: false, stack: true, data: false},
		{name: "data only", logNetwork: false, logNetworkData: true, stack: false, data: true},
		{name: "both", logNetwork: true, logNetworkData: true, stack: true, data: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			buf := new(bytes.Buffer)
			h := slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})
			nh, ndl := networkLoggers(h, test.logNetwork, test.logNetworkData)

			payload := []byte{0xde, 0xad, 0xbe, 0xef}
			// The session adds its own attributes and attaches the data to its records.
			sl := slog.New(nh).With(slog.String("peer", "10.0.0.1:6868"))
			sl.Debug("Sending data", slog.Int("len", len(payload)), logging.Data(payload))
			sl.Debug("Data sent successfully")
			ndl.Debug("Sending to network", logging.Data(payload))

			out := buf.String()
			const encoded = "3q2+7w=="
			assert.Equal(t, test.stack, bytes.Contains(buf.Bytes(), []byte(`msg="Sending data" peer=10.0.0.1:6868 len=4`)), out)
			assert.Equal(t, test.stack, bytes.Contains(buf.Bytes(), []byte("Data sent successfully")), out)
			assert.Equal(t, test.data, bytes.Contains(buf.Bytes(), []byte("Sending to network")), out)
			count := bytes.Count(buf.Bytes(), []byte(encoded))
			if test.data {
				require.Equal(t, 1, count, "the data must be logged once, by the data logger only: %s", out)
			} else {
				require.Zero(t, count, "the data must not be logged: %s", out)
			}
		})
	}
}
