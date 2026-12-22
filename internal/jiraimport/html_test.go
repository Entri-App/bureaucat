package jiraimport

import (
	"net/url"
	"strings"
	"testing"
)

func testRewriter() *htmlRewriter {
	site, _ := url.Parse("https://acme.atlassian.net")
	return &htmlRewriter{
		siteURL: site,
		attachmentURL: func(id string) (string, bool) {
			if id == "100" {
				return "/api/v1/uploads/u-100", true
			}
			return "", false
		},
		taskURL: func(key string) (string, bool) {
			if projectKeyOf(key) == "ENG" {
				return "/projects/ENG/tasks/" + key[len("ENG-"):], true
			}
			return "", false
		},
	}
}

func TestRewriteAttachmentsAndLinks(t *testing.T) {
	in := `<p class="x" style="color:red">See <a href="https://acme.atlassian.net/browse/ENG-7" class="issue-link">ENG-7</a>` +
		` and <a href="/browse/OPS-3">OPS-3</a>.</p>` +
		`<span class="image-wrap"><img src="/rest/api/3/attachment/content/100" alt="shot.png" width="40"></span>` +
		`<p><a href="/secure/attachment/100/shot.png">shot.png</a> <img src="/secure/thumbnail/555/_thumb.png" alt="gone.png"></p>`
	got := testRewriter().Rewrite(in)

	for _, want := range []string{
		`<p>See <a href="/projects/ENG/tasks/7">ENG-7</a>`,
		`<a href="https://acme.atlassian.net/browse/OPS-3">OPS-3</a>`,
		`<img src="/api/v1/uploads/u-100" alt="shot.png"/>`,
		`<a href="/api/v1/uploads/u-100">shot.png</a>`,
		`[gone.png]`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"class=", "style=", "width=", "/rest/api/3/attachment"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unexpected %q in:\n%s", unwanted, got)
		}
	}
}

func TestRewriteMentionsEmoticonsAndScripts(t *testing.T) {
	in := `<p>Hi <a href="https://acme.atlassian.net/secure/ViewProfile.jspa?accountId=abc" class="user-hover" rel="abc">Ada L</a>` +
		` <img class="emoticon" src="/images/icons/emoticons/smile.png" alt="(smile)"><script>alert(1)</script><!-- c --></p>`
	got := testRewriter().Rewrite(in)
	want := `<p>Hi @Ada L (smile)</p>`
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRewriteKeepsExternalImagesAndWrapsText(t *testing.T) {
	r := testRewriter()
	if got := r.Rewrite(`<img src="https://cdn.example.com/a.png" alt="a">`); got != `<img src="https://cdn.example.com/a.png" alt="a"/>` {
		t.Errorf("external image = %q", got)
	}
	if got := r.Rewrite("plain text"); got != "<p>plain text</p>" {
		t.Errorf("plain text = %q", got)
	}
	if got := r.Rewrite("   "); got != "" {
		t.Errorf("blank = %q", got)
	}
	if got := r.Rewrite(`<pre class="code-java">a &lt; b</pre>`); got != `<pre>a &lt; b</pre>` {
		t.Errorf("code block = %q", got)
	}
}
