// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestRecordsWithoutASchemaVersion: a record that states no schema version
// is of none the client reads. One record asked for is refused
// (`schemaVersion !== 0`, DclClient.ts:171-184 at 2fc8945be), a record of a
// list is left out (`supportedRecords`, DclClient.ts:305-313). Each case
// answers the same body with the version stated first, which is accepted.
func TestRecordsWithoutASchemaVersion(t *testing.T) {
	t.Parallel()
	pki := newTestPKI(t)
	const vid, pid = datatype.VendorID(0xFFF1), uint16(0x8000)
	cert := func(version any) map[string]any {
		return stated(certRecord(pki.pai, "c3ViamVjdA==", false), version)
	}
	point := map[string]any{"vid": 65521, "pid": 1, "issuerSubjectKeyID": "AABB", "label": "l", "revocationType": 1}
	listed := func(n int, err error) (bool, error) { return n > 0, err }
	for _, c := range []struct {
		name, path string
		body       func(version any) map[string]any
		read       func(ctx context.Context, c *Client) (bool, error)
		refused    bool // an error, not an empty list
	}{
		{"certificate group", "/dcl/pki/all-certificates?subjectKeyId=AA%3ABB", func(v any) map[string]any {
			return map[string]any{"certificates": []any{stated(map[string]any{"certs": []any{cert(0)}}, v)}}
		}, func(ctx context.Context, c *Client) (bool, error) {
			got, err := c.CertificatesBySubjectKeyID(ctx, "aabb")
			return listed(len(got), err)
		}, false},
		{"certificate", "/dcl/pki/all-certificates?subjectKeyId=AA%3ABB", func(v any) map[string]any {
			return map[string]any{"certificates": []any{map[string]any{"schemaVersion": 0, "certs": []any{cert(v)}}}}
		}, func(ctx context.Context, c *Client) (bool, error) {
			got, err := c.CertificatesBySubjectKeyID(ctx, "aabb")
			return listed(len(got), err)
		}, false},
		{"model", "/dcl/model/models/65521/32768", func(v any) map[string]any {
			return map[string]any{"model": stated(map[string]any{"vid": 65521, "pid": 32768}, v)}
		}, func(ctx context.Context, c *Client) (bool, error) {
			_, err := c.Model(ctx, vid, pid)
			return err == nil, err
		}, true},
		{"model versions", "/dcl/model/versions/65521/32768", func(v any) map[string]any {
			return map[string]any{"modelVersions": stated(map[string]any{"vid": 65521, "pid": 32768, "softwareVersions": []int{1}}, v)}
		}, func(ctx context.Context, c *Client) (bool, error) {
			got, err := c.ModelVersions(ctx, vid, pid)
			return listed(len(got), err)
		}, true},
		{"model version", "/dcl/model/versions/65521/32768/2", func(v any) map[string]any {
			return map[string]any{"modelVersion": stated(versionRecord(2, "https://example.invalid/2.ota", "1234", "c2hh", 1), v)}
		}, func(ctx context.Context, c *Client) (bool, error) {
			_, err := c.ModelVersion(ctx, vid, pid, 2)
			return err == nil, err
		}, true},
		{"compliance info", "/dcl/compliance/compliance-info/65521/32768/2/matter", func(v any) map[string]any {
			return map[string]any{"complianceInfo": stated(map[string]any{"vid": 65521, "pid": 32768, "softwareVersion": 2, "certificationType": "matter"}, v)}
		}, func(ctx context.Context, c *Client) (bool, error) {
			_, err := c.ComplianceInfo(ctx, vid, pid, 2, "matter")
			return err == nil, err
		}, true},
		{"vendor", "/dcl/vendorinfo/vendors", func(v any) map[string]any {
			return map[string]any{"vendorInfo": []any{stated(map[string]any{"vendorID": 65521, "vendorName": "v"}, v)}}
		}, func(ctx context.Context, c *Client) (bool, error) {
			got, err := c.Vendors(ctx)
			return listed(len(got), err)
		}, false},
		{"revocation point", "/dcl/pki/revocation-points", func(v any) map[string]any {
			return map[string]any{"PkiRevocationDistributionPoint": []any{stated(point, v)}}
		}, func(ctx context.Context, c *Client) (bool, error) {
			got, err := c.RevocationPoints(ctx)
			return listed(len(got), err)
		}, false},
		{"revocation points of an issuer", "/dcl/pki/revocation-points/AABB", func(v any) map[string]any {
			return map[string]any{"pkiRevocationDistributionPointsByIssuerSubjectKeyID": stated(map[string]any{"points": []any{stated(point, 0)}}, v)}
		}, func(ctx context.Context, c *Client) (bool, error) {
			got, err := c.RevocationPointsByIssuer(ctx, "AABB")
			return listed(len(got.Points), err)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for _, version := range []any{0, nil} {
				f := newFakeDCL(t)
				f.json(c.path, 200, c.body(version))
				got, err := c.read(context.Background(), f.client())
				if want := version == 0; got != want || (err != nil) != (!want && c.refused) {
					t.Errorf("schema version %v: read %t (%v)", version, got, err)
				}
			}
		})
	}
}

// stated is record with schemaVersion set to version, or without the field
// for nil.
func stated(record map[string]any, version any) map[string]any {
	out := map[string]any{}
	for k, v := range record {
		out[k] = v
	}
	delete(out, "schemaVersion")
	if version != nil {
		out["schemaVersion"] = version
	}
	return out
}
