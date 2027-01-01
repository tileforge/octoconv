//go:build integration

package workerproto

import (
	"math/big"
	"testing"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/audit"
)

func TestAuditDistinguishesCertificateRevocations(t *testing.T) {
	pool := testPool(t)
	id := uuid.New()
	issuer := uuid.NewString()
	ctx := audit.CLI(t.Context())
	repo := NewRepo(pool)
	for _, decimal := range []string{"9223372036854775808123", "9223372036854775808124", "9223372036854775808124"} {
		serial, ok := new(big.Int).SetString(decimal, 10)
		if !ok {
			t.Fatal("invalid fixture")
		}
		if err := repo.DenylistSerial(ctx, id, serial, issuer); err != nil {
			t.Fatal(err)
		}
	}
	page, err := audit.NewStore(pool).List(ctx, audit.Filter{Target: &id, Category: "worker", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 2 || page.Events[0].Details.CertificateSerial != "9223372036854775808124" ||
		page.Events[1].Details.CertificateSerial != "9223372036854775808123" {
		t.Fatalf("missing or duplicate certificate revocations: %+v", page)
	}
}
