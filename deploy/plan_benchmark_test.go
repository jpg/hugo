//go:build withdeploy && deploybench

package deploy

import (
	"crypto/md5"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/gohugoio/hugo/cache/filecache"
	"github.com/gohugoio/hugo/config"
	"github.com/gohugoio/hugo/deploy/deployconfig"
	"github.com/gohugoio/hugo/hugofs"
	"github.com/gohugoio/hugo/media"
	"github.com/spf13/afero"
	"gocloud.dev/blob"
)

type planObject struct {
	Size     int64
	Sum      [md5.Size]byte
	Encoding string
	Type     string
	Control  string
}

// TestLocalPlan measures the local deployment work only. It has no bucket,
// credentials, network calls, or access to the upload and deletion paths.
func TestLocalPlan(t *testing.T) {
	c := qt.New(t)
	src := os.Getenv("PLAN_DIR")
	if src == "" {
		t.Skip("set PLAN_DIR")
	}
	fs := hugofs.NewBasePathFs(afero.NewOsFs(), src)
	cfg, err := config.FromFile(afero.NewOsFs(), os.Getenv("PLAN_CONFIG"))
	c.Assert(err, qt.IsNil)
	d := newDeployer()
	d.cfg, err = deployconfig.DecodeConfig(cfg)
	c.Assert(err, qt.IsNil)
	d.cfg.Workers = 10
	c.Assert(len(d.cfg.Targets) > 0, qt.IsTrue)
	d.target = d.cfg.Targets[0]
	c.Assert(d.target.StripIndexHTML, qt.IsFalse, qt.Commentf("use unmodified deployment keys for this comparison"))
	if dir := os.Getenv("PLAN_CACHE"); dir != "" {
		d.store = filecache.NewCache(hugofs.NewBasePathFs(afero.NewOsFs(), dir), filecache.FileCacheConfig{Dir: dir, MaxAge: -1})
	}
	want := make(map[string]planObject)
	remote := make(map[string]*blob.ListObject)
	if name := os.Getenv("PLAN_REMOTE"); name != "" {
		data, err := os.ReadFile(name)
		c.Assert(err, qt.IsNil)
		c.Assert(json.Unmarshal(data, &want), qt.IsNil)
		for k, v := range want {
			remote[k] = &blob.ListObject{Key: k, Size: v.Size, MD5: v.Sum[:]}
		}
	}
	start := time.Now()
	local, err := d.walkLocal(fs, d.cfg.Matchers, d.target.IncludeGlob, d.target.ExcludeGlob, media.DefaultTypes, nil, remote)
	c.Assert(err, qt.IsNil)
	walk := time.Since(start)
	uploads, deletes := d.findDiffs(local, remote, false)
	for _, u := range uploads {
		c.Assert(len(u.Local.MD5()), qt.Equals, md5.Size)
	}
	elapsed := time.Since(start)
	hits := d.summary.CompressionHits
	plan := make(map[string]planObject, len(local))
	changed := 0
	var total, brBytes int64
	var br, gzip int
	for k, lf := range local {
		o := planObject{lf.UploadSize, [md5.Size]byte(lf.MD5()), lf.ContentEncoding(), lf.ContentType(), lf.CacheControl()}
		plan[k] = o
		total += o.Size
		if o.Encoding == "br" {
			br++
			brBytes += o.Size
		}
		if o.Encoding == "gzip" {
			gzip++
		}
		if remote[k] == nil || o != want[k] {
			changed++
		}
	}
	fmt.Printf("plan files=%d br=%d gzip=%d hit=%d uploads=%d deletes=%d bytes=%d brbytes=%d changed=%d walk=%.3f total=%.3f\n", len(local), br, gzip, hits, len(uploads), len(deletes), total, brBytes, changed, walk.Seconds(), elapsed.Seconds())
	if name := os.Getenv("PLAN_SAVE"); name != "" {
		data, err := json.Marshal(plan)
		c.Assert(err, qt.IsNil)
		c.Assert(os.WriteFile(name, data, 0600), qt.IsNil)
	}
	for variable, actual := range map[string]int{
		"PLAN_EXPECT_CHANGES": changed,
		"PLAN_EXPECT_UPLOADS": len(uploads),
		"PLAN_EXPECT_HITS":    hits,
		"PLAN_EXPECT_DELETES": len(deletes),
	} {
		if s := os.Getenv(variable); s != "" {
			n, err := strconv.Atoi(s)
			c.Assert(err, qt.IsNil)
			c.Assert(actual, qt.Equals, n, qt.Commentf("%s", variable))
		}
	}
}
