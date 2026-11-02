package models4datatug

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"
)

const sharedProjectLinkageGuardValidEpoch = "0123456789abcdef0123456789abcdef"

func TestSharedProjectLinkageGuardCoverageModelsValidateProjectLifecycleEpoch(t *testing.T) {
	tests := []struct {
		name    string
		epoch   string
		wantErr bool
	}{
		{name: "canonical", epoch: sharedProjectLinkageGuardValidEpoch},
		{name: "canonical_uppercase_hex_digits_rejected", epoch: "0123456789ABCDEF0123456789ABCDEF", wantErr: true},
		{name: "empty", epoch: "", wantErr: true},
		{name: "short", epoch: "0123456789abcdef", wantErr: true},
		{name: "too_short_by_one", epoch: sharedProjectLinkageGuardValidEpoch[:31], wantErr: true},
		{name: "too_long_by_one", epoch: sharedProjectLinkageGuardValidEpoch + "0", wantErr: true},
		{name: "not_hex", epoch: strings.Repeat("z", 32), wantErr: true},
		{name: "mixed_case", epoch: "0123456789abcdeF0123456789abcdef", wantErr: true},
		{name: "legacy_semantic_name", epoch: "incarnation_one", wantErr: true},
		{name: "prefixed_epoch", epoch: "epoch_" + sharedProjectLinkageGuardValidEpoch[:26], wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := tt.epoch
			err := ValidateProjectLifecycleEpoch(tt.epoch)
			if tt.epoch != before {
				t.Fatalf("validator rewrote its argument: %q -> %q", before, tt.epoch)
			}
			if tt.wantErr {
				if err == nil {
					t.Fatalf("non-canonical epoch %q accepted", tt.epoch)
				}
				if err.Error() != "invalid project lifecycle epoch" {
					t.Fatalf("error = %q, want %q", err, "invalid project lifecycle epoch")
				}
				return
			}
			if err != nil {
				t.Fatalf("canonical epoch rejected: %v", err)
			}
		})
	}
}

func TestSharedProjectLinkageGuardCoverageModelsInitializeProjectLifecycleEpoch(t *testing.T) {
	t.Run("nil_receiver_is_a_no_op", func(t *testing.T) {
		var project *SharedLinkedProject
		if err := project.InitializeProjectLifecycleEpoch(); err != nil {
			t.Fatalf("nil receiver returned an error: %v", err)
		}
	})

	t.Run("mints_canonical_epoch_once", func(t *testing.T) {
		project := new(SharedLinkedProject)
		if err := project.InitializeProjectLifecycleEpoch(); err != nil {
			t.Fatalf("initialize failed: %v", err)
		}
		minted := project.ProjectLifecycleEpoch
		assertSharedProjectLinkageGuardEpoch(t, minted)
		if err := project.InitializeProjectLifecycleEpoch(); err != nil {
			t.Fatalf("second initialize failed: %v", err)
		}
		if project.ProjectLifecycleEpoch != minted {
			t.Fatalf("second initialize changed the epoch: %q -> %q", minted, project.ProjectLifecycleEpoch)
		}
	})

	t.Run("existing_canonical_epoch_is_preserved", func(t *testing.T) {
		project := &SharedLinkedProject{ProjectLifecycleEpoch: sharedProjectLinkageGuardValidEpoch}
		if err := project.InitializeProjectLifecycleEpoch(); err != nil {
			t.Fatalf("canonical existing epoch rejected: %v", err)
		}
		if project.ProjectLifecycleEpoch != sharedProjectLinkageGuardValidEpoch {
			t.Fatalf("canonical existing epoch was rewritten: %q", project.ProjectLifecycleEpoch)
		}
	})

	t.Run("empty_existing_epoch_is_minted", func(t *testing.T) {
		project := &SharedLinkedProject{}
		if err := project.InitializeProjectLifecycleEpoch(); err != nil {
			t.Fatalf("empty epoch was not minted: %v", err)
		}
		assertSharedProjectLinkageGuardEpoch(t, project.ProjectLifecycleEpoch)
	})

	t.Run("malformed_existing_epoch_errors_without_mutation", func(t *testing.T) {
		for _, malformed := range []string{"incarnation_one", strings.Repeat("A", 32), strings.Repeat("z", 32)} {
			project := &SharedLinkedProject{ProjectLifecycleEpoch: malformed}
			err := project.InitializeProjectLifecycleEpoch()
			if err == nil {
				t.Fatalf("malformed epoch %q silently accepted", malformed)
			}
			if err.Error() != "invalid project lifecycle epoch" {
				t.Fatalf("error = %q, want %q", err, "invalid project lifecycle epoch")
			}
			if project.ProjectLifecycleEpoch != malformed {
				t.Fatalf("rejected initialize rewrote the epoch: %q -> %q", malformed, project.ProjectLifecycleEpoch)
			}
		}
	})
}

func TestSharedProjectLinkageGuardCoverageModelsRotateProjectLifecycleEpoch(t *testing.T) {
	t.Run("nil_receiver_errors", func(t *testing.T) {
		var project *SharedLinkedProject
		err := project.RotateProjectLifecycleEpoch()
		if err == nil {
			t.Fatal("nil receiver was rotated")
		}
		if err.Error() != "invalid project lifecycle epoch" {
			t.Fatalf("error = %q, want %q", err, "invalid project lifecycle epoch")
		}
	})

	t.Run("empty_epoch_is_minted", func(t *testing.T) {
		project := new(SharedLinkedProject)
		if err := project.RotateProjectLifecycleEpoch(); err != nil {
			t.Fatalf("rotate of empty epoch failed: %v", err)
		}
		assertSharedProjectLinkageGuardEpoch(t, project.ProjectLifecycleEpoch)
	})

	t.Run("canonical_epoch_is_rotated_to_a_fresh_canonical_value", func(t *testing.T) {
		project := new(SharedLinkedProject)
		if err := project.InitializeProjectLifecycleEpoch(); err != nil {
			t.Fatalf("initialize failed: %v", err)
		}
		seen := map[string]struct{}{project.ProjectLifecycleEpoch: struct{}{}}
		previous := project.ProjectLifecycleEpoch
		for i := 0; i < 8; i++ {
			if err := project.RotateProjectLifecycleEpoch(); err != nil {
				t.Fatalf("rotation %d failed: %v", i, err)
			}
			rotated := project.ProjectLifecycleEpoch
			assertSharedProjectLinkageGuardEpoch(t, rotated)
			if rotated == previous {
				t.Fatalf("rotation %d reused the previous epoch %q", i, rotated)
			}
			if _, duplicate := seen[rotated]; duplicate {
				t.Fatalf("rotation %d repeated an earlier epoch %q", i, rotated)
			}
			seen[rotated] = struct{}{}
			previous = rotated
		}
	})

	t.Run("malformed_epoch_errors_without_mutation", func(t *testing.T) {
		for _, malformed := range []string{"incarnation_one", "0123456789ABCDEF0123456789ABCDEF", strings.Repeat("z", 32)} {
			project := &SharedLinkedProject{ProjectLifecycleEpoch: malformed}
			err := project.RotateProjectLifecycleEpoch()
			if err == nil {
				t.Fatalf("malformed epoch %q silently rotated", malformed)
			}
			if err.Error() != "invalid project lifecycle epoch" {
				t.Fatalf("error = %q, want %q", err, "invalid project lifecycle epoch")
			}
			if project.ProjectLifecycleEpoch != malformed {
				t.Fatalf("rejected rotation repaired the epoch: %q -> %q", malformed, project.ProjectLifecycleEpoch)
			}
		}
	})
}

// assertSharedProjectLinkageGuardEpoch asserts the minted epoch shape: 32
// lowercase hexadecimal characters that validate as canonical.
func assertSharedProjectLinkageGuardEpoch(t *testing.T, epoch string) {
	t.Helper()
	if len(epoch) != 32 {
		t.Fatalf("epoch length = %d, want 32 (%q)", len(epoch), epoch)
	}
	raw, err := hex.DecodeString(epoch)
	if err != nil || len(raw) != 16 {
		t.Fatalf("epoch is not 128-bit hex: %q %v", epoch, err)
	}
	if epoch != strings.ToLower(epoch) {
		t.Fatalf("epoch is not lowercase: %q", epoch)
	}
	if err := ValidateProjectLifecycleEpoch(epoch); err != nil {
		t.Fatalf("minted epoch is not canonical: %v", err)
	}
}

type sharedProjectLinkageGuardCollisionReader struct{}

func (sharedProjectLinkageGuardCollisionReader) Read(b []byte) (int, error) {
	for i := range b {
		b[i] = 0x5a
	}
	return len(b), nil
}

// TestSharedProjectLinkageGuardCoverageModelsEpochCollisionExhaustion uses a
// successful deterministic entropy Reader (never an error) so every attempt
// mints the same already-held epoch. The bounded retry must exhaust and refuse
// without overwriting the prior evidence.
func TestSharedProjectLinkageGuardCoverageModelsEpochCollisionExhaustion(t *testing.T) {
	colliding := strings.Repeat("5a", 16)
	previous := rand.Reader
	rand.Reader = sharedProjectLinkageGuardCollisionReader{}
	t.Cleanup(func() { rand.Reader = previous })
	project := &SharedLinkedProject{ProjectLifecycleEpoch: colliding}
	err := project.RotateProjectLifecycleEpoch()
	if err == nil || !strings.Contains(err.Error(), "could not mint a fresh project lifecycle epoch") {
		t.Fatalf("collision exhaustion error = %v", err)
	}
	if project.ProjectLifecycleEpoch != colliding {
		t.Fatalf("exhausted rotation changed the epoch: %q", project.ProjectLifecycleEpoch)
	}
}
