package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII="

// Exercise the WordPress APIs rather than synthesizing WordPress tables.
const seedBlog = `<?php
define('WP_INSTALLING',true);
$_SERVER['HTTP_HOST']='localhost';
$_SERVER['REQUEST_URI']='/';
$_SERVER['SERVER_PORT']='80';
require 'wp-load.php';
require_once ABSPATH.'wp-admin/includes/upgrade.php';
add_filter('pre_wp_mail','__return_true');
wp_install('Restore fixture','fixture_admin','admin@example.org',false,'','synthetic_blog_password');
update_option('home','http://localhost');
update_option('siteurl','http://localhost');
update_option('permalink_structure','');
$user=wp_create_user('fixture_author','fixture_author_password','author@example.org');
if(is_wp_error($user)) exit(2);
$upload=wp_upload_bits('slopack.png',null,base64_decode('` + pixel + `'),'2020-04-15 12:00:00');
if ($upload['error']) exit(3);
$post=wp_insert_post(['post_title'=>'Slopack recovery','post_content'=>'synthetic body <img src="'.$upload['url'].'">','post_status'=>'publish','post_author'=>$user]);
$attachment=wp_insert_attachment(['post_mime_type'=>'image/png','post_title'=>'An upload','post_status'=>'inherit'],$upload['file'],$post);
$comment=wp_insert_comment(['comment_post_ID'=>$post,'comment_content'=>'synthetic comment','comment_author'=>'fixture_author','user_id'=>$user,'comment_approved'=>1]);
if(!$post || !$comment || !$attachment)exit(4);
`

func TestWordPressRecovery(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("requires Docker")
	}
	if os.Getenv("COMPOSE_PROJECT_NAME") != "" || os.Getenv("COMPOSE_FILE") != "" {
		t.Fatal("unset Compose overrides for isolated tests")
	}
	helperImage = loadHelper(t)
	t.Cleanup(func() { helperImage = "" })
	for _, engine := range []string{"mysql", "mariadb"} {
		t.Run(engine, func(t *testing.T) { recoverBlog(t, engine) })
	}
}

func recoverBlog(t *testing.T, engine string) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	src, dst := unique(t, "slopack-wp-"), unique(t, "slopack-recovered-wp-")
	copyFixture(t, "../../tests/fixtures/wordpress-"+engine, src)
	down(t, src)
	dockerCompose(t, src, "", "up", "--detach", "--wait", "--wait-timeout", "150")
	dockerCompose(t, src, seedBlog, "exec", "-T", "web", "php")
	rootVar := "MYSQL_ROOT_PASSWORD"
	if engine == "mariadb" {
		rootVar = "MARIADB_ROOT_PASSWORD"
	}
	sql := func(dir, query string) string {
		return dockerCompose(t, dir, query+"\n", "exec", "-T", "db", "sh", "-ec", `export MYSQL_PWD="$`+rootVar+`"; exec `+engine+` --no-defaults --batch --skip-column-names -uroot blog`)
	}
	sql(src, `CREATE USER 'reader'@'%' IDENTIFIED BY 'fixture_reader_private';
 GRANT SELECT ON blog.* TO 'reader'@'%';
 CREATE TABLE audit_log (id INT PRIMARY KEY);
 CREATE TRIGGER remember AFTER INSERT ON wp_comments FOR EACH ROW INSERT INTO audit_log VALUES (NEW.comment_ID);
 CREATE PROCEDURE sample() SELECT COUNT(*) FROM wp_posts;
 CREATE EVENT nightly ON SCHEDULE EVERY 1 DAY DISABLE DO SELECT 1;
 CREATE VIEW blog_posts AS SELECT ID FROM wp_posts WHERE post_title='Slopack recovery';
 CREATE DATABASE extra;
 CREATE TABLE extra.items(id INT PRIMARY KEY);
 INSERT INTO extra.items VALUES(7);`)
	image, err := base64.StdEncoding.DecodeString(pixel)
	if err != nil {
		t.Fatal(err)
	}
	check := func(dir string) {
		t.Helper()
		id := sql(dir, `SELECT p.ID FROM wp_posts p JOIN wp_users u ON p.post_author=u.ID
   JOIN wp_comments c ON c.comment_post_ID=p.ID JOIN wp_posts a ON a.post_parent=p.ID
   WHERE u.user_login='fixture_author' AND p.post_title='Slopack recovery'
   AND c.comment_content='synthetic comment' AND a.post_type='attachment';`)
		if id == "" || strings.ContainsAny(id, "\t\n") {
			t.Fatalf("missing or duplicate article, author, attachment or comment: %q", id)
		}
		got := dockerCompose(t, dir, `<?php
   $article=file_get_contents('http://localhost/?p=`+id+`');
   if (!str_contains($article,'synthetic body') || !str_contains($article,'slopack.png')) exit(5);
   echo hash('sha256',file_get_contents('http://localhost/wp-content/uploads/2020/04/slopack.png'));`, "exec", "-T", "web", "php")
		if got != fmt.Sprintf("%x", sha256.Sum256(image)) {
			t.Fatalf("unexpected HTTP response for the image: %s", got)
		}
		if got := sql(dir, "SELECT id FROM extra.items;"); got != "7" {
			t.Fatalf("extra database: %q", got)
		}
		if got := dockerCompose(t, dir, "SELECT COUNT(*) FROM blog_posts;\n", "exec", "-T", "db", "sh", "-ec", `export MYSQL_PWD="$READER_PASSWORD"; exec `+engine+` --no-defaults -ureader -BN blog`); got != "1" {
			t.Fatalf("reader cannot see the restored view: %q", got)
		}
	}
	check(src)
	cp := slopack(t, "checkpoint", "working blog", "--consistency", "quiesced", "--project-dir", src)
	if cp.exit != 0 || len(cp.report.Checkpoints) != 1 || strings.Contains(cp.raw, "storage:dbdata") || !strings.Contains(cp.raw, "storage:site") || strings.Contains(cp.raw, "_private") {
		t.Fatal(cp.raw)
	}
	dockerCompose(t, src, "", "up", "--detach", "--wait")
	// With automatic discovery the extra account has no password mapping.
	// Keep the full checkpoint recoverable after the incomplete one.
	cfg, err := os.ReadFile(filepath.Join(src, ".slopack.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	putProjectFile(t, src, ".slopack.yaml", "config_version: 2\nproject: wordpress-"+engine+"\n")
	incomplete := slopack(t, "checkpoint", "automatic", "--project-dir", src)
	if incomplete.exit != 4 || !strings.Contains(incomplete.raw, "mysql.account_skipped") || strings.Contains(incomplete.raw, "storage:dbdata") || !strings.Contains(incomplete.raw, "database:db") {
		t.Fatal(incomplete.raw)
	}
	for _, r := range []result{
		slopack(t, "verify", incomplete.report.Archive),
		slopack(t, "restore", incomplete.report.Archive, "--to", dst, "--dry-run"),
	} {
		if r.exit != 4 || !strings.Contains(r.raw, "mysql.account_skipped") {
			t.Fatal(r.raw)
		}
	}
	if r := slopack(t, "prune", "--delete", cp.report.Checkpoints[0].ID, "--project-dir", src); r.exit != 3 {
		t.Fatal(r.raw)
	}
	putProjectFile(t, src, ".slopack.yaml", string(cfg))
	sql(src, "CREATE TABLE archive_queue(id int) ENGINE=MyISAM; INSERT INTO archive_queue VALUES(1);")
	if r := slopack(t, "checkpoint", "unsafe", "--project-dir", src); r.exit != 1 || !strings.Contains(r.raw, "mysql.non_transactional") || len(r.report.Checkpoints) > 0 {
		t.Fatal(r.raw)
	}
	sql(src, "DELETE FROM wp_posts WHERE post_title='Slopack recovery';")
	dockerCompose(t, src, "", "exec", "-T", "web", "php", "-r", `if(!unlink('wp-content/uploads/2020/04/slopack.png')) exit(1);`)
	if sql(src, "SELECT COUNT(*) FROM blog_posts;") != "0" {
		t.Fatal("source post still exists")
	}
	// This archive is structurally valid but lacks both the post and
	// the image referenced by the application checks.
	putProjectFile(t, src, ".slopack.yaml", strings.Replace(string(cfg), "      service: db", "      service: db\n      lock_all_tables: true", 1))
	locked := slopack(t, "checkpoint", "locked", "--project-dir", src)
	if locked.exit != 0 {
		t.Fatal(locked.raw)
	}
	putProjectFile(t, src, ".slopack.yaml", string(cfg))
	// The source is unavailable during both verification and recovery.
	dockerCompose(t, src, "", "down", "--timeout", "3")
	checkArchive := func(archive string) result {
		t.Helper()
		verify := []string{"verify", archive, "--level", "application"}
		dry := slopack(t, append(verify, "--dry-run")...)
		if dry.exit != 4 || dry.report.PlanID == "" {
			t.Fatal(dry.raw)
		}
		return slopack(t, append(verify, "--approve", dry.report.PlanID)...)
	}
	broken := checkArchive(locked.report.Archive)
	if broken.exit != 1 || broken.report.AchievedLevel != "boot" || strings.Count(broken.raw, "verify.check_failed") != 2 {
		t.Fatal(broken.raw)
	}
	verified := checkArchive(cp.report.Archive)
	if verified.exit != 0 || verified.report.AchievedLevel != "application" || len(verified.report.FileChecks) != 3 {
		t.Fatal(verified.raw)
	}
	down(t, dst)
	args := []string{"restore", cp.report.Checkpoints[0].ID, "--project-dir", src, "--to", dst, "--start"}
	plan := slopack(t, append(args, "--dry-run")...)
	if plan.exit != 0 {
		t.Fatal(plan.raw)
	}
	r := slopack(t, append(args, "--approve", plan.report.PlanID)...)
	if r.exit != 0 || len(r.report.FileChecks) != 3 || strings.Contains(r.raw, "_private") {
		t.Fatal(r.raw)
	}
	check(dst)
}
