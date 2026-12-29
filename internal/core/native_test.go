package core

import (
	lbug "github.com/LadybugDB/go-ladybug"
	"path/filepath"
	"testing"
)

func TestNativeEngine(t *testing.T) {
	cfg := lbug.DefaultSystemConfig()
	cfg.BufferPoolSize = 128 << 20
	cfg.MaxNumThreads = 2
	db, err := lbug.OpenDatabase(filepath.Join(t.TempDir(), "native.lbdb"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := lbug.OpenConnection(db)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, q := range []string{"CREATE NODE TABLE N(id STRING PRIMARY KEY, text STRING)", "CREATE (:N {id:'one',text:'hello 资产 回源'})", "INSTALL fts", "LOAD EXTENSION fts", "CALL CREATE_FTS_INDEX('N','search',['text'],stemmer := 'none')", "CALL QUERY_FTS_INDEX('N','search','hello') RETURN node.id"} {
		r, e := c.Query(q)
		if e != nil {
			t.Fatalf("%s: %v", q, e)
		}
		for r.HasNext() {
			tuple, e := r.Next()
			if e != nil {
				t.Fatal(e)
			}
			_, e = tuple.GetAsSlice()
			tuple.Close()
			if e != nil {
				t.Fatal(e)
			}
		}
		r.Close()
	}
}
