// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/discovery"
)

// TestCloseEndsTheAddressStreams: Close ends every address stream before
// it returns, the ones with an element waiting for its reader included,
// and the views they belong to close at once afterwards. A stream without
// the cache's end in its delivery kept Service.Close waiting until its
// context ended.
func TestCloseEndsTheAddressStreams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		take bool
	}{
		{"element waiting", false},
		{"idle", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			characterize(t, func(l *lan) {
				t := l.t
				l.receive(srv(chInstA, chHostA), aaaa(chHostA, "fd00::1"))
				svc := discovery.NewService(l.names, chInstA)
				first, second := svc.AddressChanges(t.Context()), svc.AddressChanges(t.Context())
				synctest.Wait() // each has its first element ready
				if tc.take {
					<-first
					<-second
					synctest.Wait()
				}
				if err := l.names.Close(); err != nil {
					t.Fatal(err)
				}
				// No synctest.Wait: the streams have ended when Close returns.
				ended := func(what string, ch <-chan discovery.AddressChange) {
					t.Helper()
					select {
					case c, ok := <-ch:
						if ok {
							t.Errorf("the %s stream delivered %v after Close", what, c)
						}
					default:
						t.Errorf("the %s stream is open after Close", what)
					}
				}
				ended("first", first)
				// The second one is not read before Service.Close.
				closed := make(chan struct{})
				go func() { svc.Close(); close(closed) }()
				synctest.Wait()
				select {
				case <-closed:
				default:
					<-second // releases Service.Close, so the bubble can end
					t.Fatal("Service.Close hangs on a closed cache")
				}
				ended("second", second)
			})
		})
	}
}
