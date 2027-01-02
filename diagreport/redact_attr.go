// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// attrClass is what the public variant makes of an attribute's value.
type attrClass struct {
	// value replaces an identifier; nil for a class that names none.
	value func(p *publicizer, v string) string
	// text keeps a value for the free-text scrubber.
	text bool
	// max is the greatest whole number the class keeps; a greater one, and
	// any other text, is hashed.
	max uint64
}

// attrHidden is what the public variant states in place of a value whose
// hash would say nothing.
const attrHidden = "(hidden)"

// unclassified is the class of a key [attrKeys] does not hold: of its
// values only those that name nothing by themselves stay. Three digits are
// this module's judgement: enough for a host's counts, fewer than a
// discriminator, a PIN or a serial number has.
var unclassified = attrClass{max: 999}

// attrKeys are the classes of the attribute keys, by the last segment of a
// dotted key: every key of this module's log records
// (docs/guides/observability.md, held to it by TestAttributeKeysClassified)
// and those a host's section shares with them.
var attrKeys = func() map[string]attrClass {
	out := map[string]attrClass{}
	add := func(c attrClass, keys string) {
		for _, k := range strings.Fields(keys) {
			out[k] = c
		}
	}
	id := func(class string) attrClass {
		return attrClass{value: func(p *publicizer, v string) string { return p.token(class, v) }}
	}
	// Identifiers of a home, a network, a device or a person.
	add(id("id"), `name network proxy device service label node_label peripheral
		serial skid akid subject rotating_id resumption_id adapter file url also_named_by`)
	add(attrClass{value: (*publicizer).ipList}, "address addresses peer src target targets srv_target listen central")
	add(attrClass{value: (*publicizer).host}, "host hostname host_name")
	add(attrClass{value: (*publicizer).instance}, "instance candidate qname")
	add(attrClass{value: (*publicizer).mac}, "mac")
	add(attrClass{value: (*publicizer).iface}, "iface interface")
	add(id("net"), `ssid network_name ext_address ext_pan_id extended_pan_id mesh_local_prefix pan_id network_id
		partition_id border_router`)
	add(attrClass{value: func(p *publicizer, v string) string { return p.id64("node", v) }},
		`node_id node client_node_id source_node_id noc_subject_node_id monitored_subject uri_node
		provider check_in_node_id case_admin_subject`)
	add(attrClass{value: (*publicizer).nodeList}, "nodes")
	add(attrClass{value: func(p *publicizer, v string) string { return p.id64("fabric", v) }}, "fabric_id noc_subject_fabric_id fabric")
	// A 12-bit value and what the capture replaced already.
	add(attrClass{value: func(*publicizer, string) string { return attrHidden }},
		"discriminator short_discriminator passcode manual_code qr_code pending_key key")
	// Descriptions, states and errors, which name no identifier of their own
	// (the free-text scrubber still replaces any it finds); and a device's
	// model, paramset and parameter, which name a product type or a schema
	// entry, never one installation.
	add(attrClass{text: true}, `err error reason why hint step phase state status result outcome code kind
		transport origin event discovery command attribute cluster check level policy mode role direction code_kind
		entry subsystem protocol opcode message detail model paramset parameter table`)
	// Sizes and offsets, which pass 32 bits.
	add(attrClass{max: math.MaxUint64}, "bytes length max_length start_offset skip_bytes last_offset")
	// Every other key of the module: a count, a code, an id of a session, an
	// exchange or a schema element, a size or a time. A greater number is a
	// random id (a request's, a span's), which its hash keeps comparable.
	add(attrClass{max: math.MaxUint32}, `fabric_index endpoint session_id exchange_id message_id subscription_id
		from_session_id to_session_id subscription_count group_id interruption
		accept_test accepted_findings ack_counter action active_mode_threshold active_preset_handle
		additional_mrp_delay address_index adjusted admin_vendor_id advertised_ms advertising after age att_mtu
		attempt attested_product_id attested_vendor_id attribute_reports attribute_set attribute_statuses attributes
		authorities auxiliary_acl backoff block_counter boot_reason bridged_endpoints budget built_at by camera
		camera_endpoint can_consent category cause ceiling changed channel chunk chunks cleared client_type closed
		cluster_message_id cluster_set codec color_mode command_name concurrent configured_ms conn connect_error
		connected consecutive_errors context cooldown count counter counter_start country csa_test_root current
		datagram_bytes debug deferred delay device_type drive dropped duplicate encrypted endpoint_set endpoints
		entries event_paths event_reports events examined exchanges expected fabric_filtered fallback family
		feature_flags features field file_designator final floor force former formerly fragment_size from
		from_frame_rate general_code github grace holds hw_version icac_bytes ideal ids ignored image_uri in incoming
		initial_events initial_reports instead_of interfaces interval invoke_fabric_index invokes ipk_len ipv4 ipv6
		key_set keys last_counter left links location lockout max max_attempts max_block_size max_bytes
		max_concurrent_encoders max_errors max_interval max_resolution measurement_seen message_bytes metadata_bytes
		min min_interval missing more networking_status new next_check_in next_query noc_bytes note notifier_ok
		offered offline op original_bytes orphaned ota ota_endpoint outgoing panic parent part path path_index paths
		payload_bytes peer_endpoint port preset_handle previous processed product_id production profile protocol_code
		protocol_id protocols queued rearm_for recovered recovered_total reestablished registered report reported
		reports req_paths request_id requirement resp responder response_type responses resumed retained
		retransmission retry retry_in retry_limit rssi rule running schedule_handle scope send_failures send_interval
		served serving sessions silent since_last_restart source source_endpoint span_id stack stage status_code
		status_name statuses stored stored_fabrics stored_nodes stream_id supported suppress_response suppressed_since_last
		sw_version sw_version_string tcp test timed timeout timeout_ms tls_endpoint_id to to_frame_rate token_bytes token_id took
		total total_endpoints track trimmed_bytes type undecodable under_pending_key up user_consent_needed users valid
		valid_mapping value value_type values vendor_id vendors version violation webrtc_session_id what with_paths within`)
	return out
}()

// attr is the value of the attribute key in the public variant.
func (p *publicizer) attr(key, v string) string {
	c, ok := attrKeys[lastKey(key)]
	if !ok {
		c = unclassified
	}
	switch {
	case v == "" || v == redacted || c.text:
		return v
	case c.value != nil:
		return c.value(p, v)
	case namesNothing(v, c.max):
		return v
	case ok:
		// A term of the key's own vocabulary, not one free text is searched
		// for.
		return p.opaque(v)
	}
	return p.token("v", v)
}

// redacted is what the capture states in a secret's place.
const redacted = "[redacted]"

// lastKey is key's last dotted segment (a group's attribute).
func lastKey(key string) string {
	if i := strings.LastIndexByte(key, '.'); i >= 0 {
		return key[i+1:]
	}
	return key
}

// numberValue is a decimal number, its whole part apart.
var numberValue = regexp.MustCompile(`^[+-]?(\d+)(\.\d+)?$`)

// namesNothing reports a value that is a boolean, a duration with its unit
// or a number whose whole part is at most limit.
func namesNothing(v string, limit uint64) bool {
	if v == "true" || v == "false" {
		return true
	}
	if m := numberValue.FindStringSubmatch(v); m != nil {
		n, err := strconv.ParseUint(m[1], 10, 64)
		return err == nil && n <= limit && (m[2] == "" || limit > unclassified.max || len(m[2]) <= 4)
	}
	_, err := time.ParseDuration(v)
	return err == nil
}

// ipList hashes each address of a list a log attribute carries ("[a b]",
// "a, b" or one address); a value that holds none is hashed whole.
func (p *publicizer) ipList(v string) string {
	out, n := p.replaceAddresses(v)
	if n == 0 {
		return p.token("addr", v)
	}
	return out
}

// nodeList hashes each node id of a list ("[1 2]"); the key also carries how
// many nodes there are, a number without brackets.
func (p *publicizer) nodeList(v string) string {
	ids, ok := strings.CutPrefix(v, "[")
	if !ok {
		if namesNothing(v, unclassified.max) {
			return v
		}
		return p.id64("node", v)
	}
	list := strings.Fields(strings.TrimSuffix(ids, "]"))
	for i, id := range list {
		list[i] = p.id64("node", id)
	}
	return "[" + strings.Join(list, " ") + "]"
}
