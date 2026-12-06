package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// The benchmark measures the ranked list query against a synthetic local
// database (10,000 identities, 100,000 inbound events, 30,000 jobs, 10,000
// orders). It is not a concurrency or production I/O test.
func BenchmarkCatalogList(b *testing.B) {
	ctx := b.Context()
	s, err := Open(ctx, filepath.Join(b.TempDir(), "catalog.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	const dataset = `
WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<10000)
INSERT INTO users(id,bot,chat) SELECT i,'bot',printf('chat-%d',i) FROM seq;
INSERT INTO catalog_profiles(user_id,messages,last_seen) SELECT id,10,id FROM users;
WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<10)
INSERT INTO inbound SELECT id,printf('msg-%d',i),i FROM users CROSS JOIN seq;
WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<3)
INSERT INTO jobs(user_id,message_id,state,credit,created_at,updated_at)
 SELECT id,printf('msg-%d',i),'delivered','paid',i,i FROM users CROSS JOIN seq;
INSERT INTO offers VALUES('sample',1);
INSERT INTO offer_versions VALUES('sample',1,'sample',100,1,0,1,'benchmark',1);
INSERT INTO orders(id,user_id,offer_id,offer_version,offer_name,credits,price_cents,currency,provider,state,created_at,paid_at)
 SELECT printf('order-%d',id),id,'sample',1,'sample',1,100,'BRL','mercadopago','paid',id,id FROM users;
INSERT INTO credit_events(operation,user_id,credit,kind,delta,at)
 SELECT printf('grant-%d',id),id,'free','grant',2,1 FROM users;`
	if err := s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, dataset)
		return err
	}); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		p, err := s.ListCatalogUsers(ctx, CatalogQuery{Filter: "paying", Sort: "spend", Limit: 25})
		if err != nil || len(p.Users) != 25 || !p.HasNext {
			b.Fatalf("list failed: %d rows, next=%v, error=%v", len(p.Users), p.HasNext, err)
		}
	}
}
