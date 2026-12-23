package test

import (
	"context"
	"crypto/rand"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/auth"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/secrets"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
)

// A local-RP identity from before the post-quantum LinkKeys SDK is replaced
// once and stored: a second start must keep the new fingerprint, because an
// operator approves it by hand. A damaged bundle is never replaced.
func TestLocalRPIdentityRekey(t *testing.T) {
	ctx := context.Background()
	ds := requireDataStore(t)
	keys, err := secrets.LoadOrCreateMasterKeys(testDB)
	require.NoError(t, err)

	prevName := config.LocalRPName
	config.LocalRPName = "rekey-test"
	t.Cleanup(func() {
		config.LocalRPName = prevName
		testDB.Where("name = ?", models.AuthCredentialLocalRPIdentity).Delete(&models.AuthCredential{})
	})

	// Classical bundle: magic, two 32-byte private keys, descriptor length 0.
	classical := make([]byte, 72)
	_, err = rand.Read(classical[4:68])
	require.NoError(t, err)
	copy(classical, "LKI1")
	require.NoError(t, auth.StoreCredential(ctx, ds, keys, models.AuthCredentialLocalRPIdentity, classical))

	first, err := auth.NewLocalRPBackend(ctx, ds, keys)
	require.NoError(t, err)
	second, err := auth.NewLocalRPBackend(ctx, ds, keys)
	require.NoError(t, err)
	require.Equal(t, first.Fingerprint(), second.Fingerprint())

	damaged := append([]byte("XXXX"), classical[4:]...)
	require.NoError(t, auth.StoreCredential(ctx, ds, keys, models.AuthCredentialLocalRPIdentity, damaged))
	_, err = auth.NewLocalRPBackend(ctx, ds, keys)
	require.Error(t, err)
	stored, err := auth.LoadCredential(ctx, ds, keys, models.AuthCredentialLocalRPIdentity)
	require.NoError(t, err)
	require.Equal(t, damaged, stored)
}
