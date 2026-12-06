//! Project skills edited in Local Mixtape: committed in the person's own checkout, on
//! `main`, under the hub's save rules, with nothing pushed.

use std::fs;
use std::path::Path;
use std::process::Command;

use mixtape_client::config::{Config, Paths};
use mixtape_client::projects::{self, Saved};

fn git(dir: &Path, args: &[&str]) -> String {
    let out = Command::new("git")
        .current_dir(dir)
        .args(args)
        .env_remove("GIT_DIR")
        .env_remove("GIT_WORK_TREE")
        .output()
        .unwrap();
    assert!(
        out.status.success(),
        "git {args:?}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8_lossy(&out.stdout).trim().to_owned()
}

struct Setup {
    _tmp: tempfile::TempDir,
    paths: Paths,
    config: Config,
    shop: std::path::PathBuf,
}

fn setup() -> Setup {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let shop = home.join("Projects/shop");
    fs::create_dir_all(shop.join(".agents/skills/deploy")).unwrap();
    git(&shop, &["init", "--quiet", "--initial-branch=main"]);
    git(&shop, &["config", "user.name", "Test"]);
    git(&shop, &["config", "user.email", "test@example.invalid"]);
    git(&shop, &["config", "commit.gpgsign", "false"]);
    fs::write(shop.join("AGENTS.md"), "# Shop\n").unwrap();
    fs::write(
        shop.join(".agents/skills/deploy/SKILL.md"),
        "---\nname: deploy\n---\nShip it.\n",
    )
    .unwrap();
    git(&shop, &["add", "."]);
    git(&shop, &["commit", "--quiet", "-m", "init"]);
    let config = Config {
        hub: "https://hub.example".into(),
        client_id: "c".into(),
        token: "t".into(),
        machine: "box".into(),
        adopt: Vec::new(),
        project_roots: vec!["~/Projects".into()],
        memory_store: None,
        cookies: mixtape_client::config::CookiesConfig::default(),
        artifacts: mixtape_client::config::ArtifactsConfig::default(),
    };
    Setup {
        paths: Paths::new(&home),
        config,
        shop,
        _tmp: tmp,
    }
}

#[test]
fn an_edit_is_one_commit_of_that_file_in_the_checkout() {
    let s = setup();
    let found = projects::found(&s.paths, &s.config);
    assert_eq!(found.len(), 1);
    assert_eq!(found[0].project.name.as_str(), "shop");
    assert_eq!(found[0].skills, ["deploy"]);
    assert_eq!(found[0].shown, "~/Projects/shop");

    let opened = projects::open(&s.paths, &s.config, "shop", "deploy").unwrap();
    assert_eq!(opened.text, "---\nname: deploy\n---\nShip it.\n");
    // Something else uncommitted in the checkout is left alone.
    fs::write(s.shop.join("AGENTS.md"), "# Shop, being edited by hand\n").unwrap();
    let saved = projects::save(
        &s.paths,
        &s.config,
        "shop",
        "deploy",
        "---\nname: deploy\n---\nShip it on Fridays.\n",
        &opened.base,
    )
    .unwrap();
    let Saved::Committed(sha) = saved else {
        panic!("{saved:?}")
    };
    assert!(git(&s.shop, &["rev-parse", "HEAD"]).starts_with(&sha));
    assert_eq!(
        git(&s.shop, &["log", "-1", "--format=%s"]),
        "Edit deploy in Mixtape"
    );
    assert_eq!(
        git(&s.shop, &["show", "--name-only", "--format=", "HEAD"]),
        ".agents/skills/deploy/SKILL.md"
    );
    assert_eq!(git(&s.shop, &["status", "--porcelain"]), "M AGENTS.md");

    // The same text again commits nothing.
    let again = projects::open(&s.paths, &s.config, "shop", "deploy").unwrap();
    let same = projects::save(
        &s.paths,
        &s.config,
        "shop",
        "deploy",
        &again.text,
        &again.base,
    )
    .unwrap();
    assert_eq!(same, Saved::Unchanged);
}

#[test]
fn the_save_rules_refuse_and_change_nothing() {
    let s = setup();
    let opened = projects::open(&s.paths, &s.config, "shop", "deploy").unwrap();
    let file = s.shop.join(".agents/skills/deploy/SKILL.md");
    let head = git(&s.shop, &["rev-parse", "HEAD"]);

    // Changed since it was opened (and so uncommitted): refused, the hand edit kept.
    fs::write(&file, "edited elsewhere\n").unwrap();
    let err = projects::save(
        &s.paths,
        &s.config,
        "shop",
        "deploy",
        "mine\n",
        &opened.base,
    )
    .unwrap_err();
    assert!(err.contains("uncommitted"), "{err}");
    assert_eq!(fs::read_to_string(&file).unwrap(), "edited elsewhere\n");
    git(&s.shop, &["checkout", "--quiet", "--", "."]);

    // Not on main: refused.
    git(&s.shop, &["switch", "--quiet", "-c", "feature"]);
    let err = projects::save(
        &s.paths,
        &s.config,
        "shop",
        "deploy",
        "mine\n",
        &opened.base,
    )
    .unwrap_err();
    assert!(err.contains("not main"), "{err}");
    git(&s.shop, &["switch", "--quiet", "main"]);

    // A stale fingerprint: refused, nothing written.
    let err = projects::save(&s.paths, &s.config, "shop", "deploy", "mine\n", "0000").unwrap_err();
    assert!(err.contains("changed since you opened it"), "{err}");
    assert_eq!(git(&s.shop, &["rev-parse", "HEAD"]), head);
    assert_eq!(git(&s.shop, &["status", "--porcelain"]), "");

    // Only skills that are there, by plain names.
    for (p, k) in [
        ("shop", "../../etc"),
        ("..", "deploy"),
        ("other", "deploy"),
        ("shop", "nope"),
    ] {
        assert!(
            projects::open(&s.paths, &s.config, p, k).is_err(),
            "{p}/{k}"
        );
    }
}
