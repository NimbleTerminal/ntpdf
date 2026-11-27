// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package crypt_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/crypt"
)

func TestEncryptedMicroFixtures(t *testing.T) {
	ctx := context.Background()
	strict := native.StrictProfile()

	cases := []struct {
		file     string
		wantFeat native.Feature
		wantDec  native.Feature
	}{
		{"07-crypt-rc4-empty.pdf", native.FeatureCryptRC4, ""},
		{"08-crypt-aes128-empty.pdf", native.FeatureCryptAES128, ""},
		{"09-crypt-aes256-empty.pdf", native.FeatureCryptAES256, ""},
		{"10-crypt-user-password.pdf", native.FeatureCryptAES128, native.FeatureEncryptedPassword},
	}

	for _, tc := range cases {
		raw, err := os.ReadFile(filepath.Join("..", "..", "conformance", "testdata", "micro", tc.file))
		if err != nil {
			t.Fatalf("read %s: %v", tc.file, err)
		}
		res, err := cos.OpenDetailed(ctx, raw, strict)
		if tc.wantDec != "" {
			var dec *native.DeclinedError
			if !errors.As(err, &dec) || len(dec.Features) != 1 || dec.Features[0] != tc.wantDec {
				t.Fatalf("%s: expected DECLINED(%s), got %v", tc.file, tc.wantDec, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", tc.file, err)
		}
		// Decode encrypted content stream (object 4) and verify decrypted bytes == "q Q\n"
		val, err := res.File.Resolve(ctx, cos.Ref{Obj: 4, Gen: 0})
		if err != nil {
			t.Fatalf("%s: resolve obj 4: %v", tc.file, err)
		}
		st, ok := val.(*cos.Stream)
		if !ok {
			t.Fatalf("%s: obj 4 is %T, want *cos.Stream", tc.file, val)
		}
		plain, err := res.File.DecodeStream(ctx, st)
		if err != nil {
			t.Fatalf("%s: DecodeStream: %v", tc.file, err)
		}
		if string(plain) != "q Q\n" {
			t.Fatalf("%s: decrypted stream = %q, want %q", tc.file, plain, "q Q\n")
		}
	}
}

func TestPubKeyHandlerDeclinesCleanly(t *testing.T) {
	_, err := crypt.NewHandler(crypt.Params{Filter: "Adobe.PubSec"}, native.StrictProfile())
	var dec *native.DeclinedError
	if !errors.As(err, &dec) || len(dec.Features) != 1 || dec.Features[0] != native.FeatureCryptPubKey {
		t.Fatalf("expected DECLINED(crypt-pubkey), got %v", err)
	}
}
