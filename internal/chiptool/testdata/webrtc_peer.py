# SPDX-License-Identifier: Apache-2.0
# Copyright (C) 2026 The go-fabric Authors.
#
# One WebRTC peer connection for the certification cases whose step is "the
# session is established" (TC-WEBRTCR-2.3 to 2.5): the module carries no media
# stack, so the harness brings the DUT controller's end of the connection. It
# is the libdatachannel client of the harness image's third Python controller
# (/opt/matter-webrtc), used without that controller: the native client needs
# no CHIP stack (matter/webrtc/library_handle.py at 043d5633).
#
# Run in the harness container with /opt/matter-webrtc/bin/python3. One JSON
# object per line on stdin, one answer per line on stdout:
#   {"op": "offer"}                                  -> {"sdp": ...}
#   {"op": "answer", "sdp": <offer>}                 -> {"sdp": ...}
#   {"op": "accept", "sdp": <answer>}                -> {}
#   {"op": "add", "candidates": [{"candidate", "mid"}]} -> {}
#   {"op": "state"} -> {"state", "connected", "candidates": [...]}
# "connected" is true once the connection has reported that state, whatever it
# reports later; "candidates" are those gathered since the last answer. An
# operation that fails answers {"error": ...}. The end of stdin ends the peer.
import json
import os
import sys
import threading

# The native library logs to file descriptor 1; the answers keep it to
# themselves.
answers = os.fdopen(os.dup(1), "w", buffering=1)
os.dup2(2, 1)

from matter.webrtc.libdatachannel_webrtc_client import LibdatachannelWebRTCClient  # noqa: E402

DESCRIPTION_TIMEOUT = 20


class Peer:
    def __init__(self):
        self.lock = threading.Lock()
        self.states = []
        self.gathered = []
        self.described = threading.Event()
        self.client = LibdatachannelWebRTCClient()
        self.client.on_local_description(lambda sdp, kind: self.described.set())
        self.client.on_ice_candidate(self.on_candidate)
        self.client.on_state_change(self.on_state)
        # No STUN server: both ends run on the runner's own network.
        self.client.create_peer_connection("")

    def on_candidate(self, candidate, mid):
        with self.lock:
            self.gathered.append({"candidate": candidate, "mid": mid})

    def on_state(self, state):
        with self.lock:
            self.states.append(state.lower())

    def local(self):
        if not self.described.wait(DESCRIPTION_TIMEOUT):
            raise RuntimeError("the peer connection produced no local description")
        return {"sdp": self.client.get_local_description()}

    def perform(self, req):
        op = req["op"]
        if op == "offer":
            self.client.create_offer()
            return self.local()
        if op == "answer":
            self.client.set_remote_description(req["sdp"], "offer")
            self.client.create_answer()
            # The library's answer leaves the DTLS role open (a=setup:actpass),
            # which an answer may not (RFC 8842 section 5.3) and the other
            # end's libdatachannel refuses; the answerer is the client.
            answer = self.local()
            answer["sdp"] = answer["sdp"].replace("a=setup:actpass", "a=setup:active")
            return answer
        if op == "accept":
            self.client.set_remote_description(req["sdp"], "answer")
            return {}
        if op == "add":
            for c in req["candidates"]:
                self.client.add_ice_candidate(c["candidate"], c["mid"])
            return {}
        if op == "state":
            with self.lock:
                gathered, self.gathered = self.gathered, []
                return {"state": self.states[-1] if self.states else "new",
                        "connected": "connected" in self.states, "candidates": gathered}
        raise ValueError(f"unknown operation {op!r}")


def main():
    peer = Peer()
    for line in sys.stdin:
        try:
            answer = peer.perform(json.loads(line))
        except Exception as e:  # the caller decides; the peer stays
            answer = {"error": f"{type(e).__name__}: {e}"}
        answers.write(json.dumps(answer) + "\n")
    # The library's threads outlive the interpreter's shutdown.
    os._exit(0)


if __name__ == "__main__":
    main()
