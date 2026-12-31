//! Go scaffolds must work as standalone modules, without a workspace or a module proxy.

mod support;

use std::fs;
use std::path::Path;
use std::process::{Command, Output};
use support::{json, repo_root, said, tear_bin};

fn init(cwd: &Path, dest: &Path, args: &[&str]) -> Output {
    Command::new(tear_bin())
        .current_dir(cwd)
        .arg("init")
        .arg(dest)
        .args(["--lang", "go"])
        .args(args)
        .output()
        .unwrap()
}

fn go(dir: &Path, args: &[&str]) -> Output {
    Command::new("go")
        .current_dir(dir)
        .env("GOWORK", "off")
        .env("GOPROXY", "off")
        .env("GOTOOLCHAIN", "local")
        .env("CGO_ENABLED", if args[0] == "test" { "1" } else { "0" })
        .env("PBT_SEED", "42")
        .env("PBT_FAILURE_DIR", "none")
        .env_remove("PBT_REPLAY")
        .env_remove("PBT_REPLAY_FILE")
        .args(args)
        .output()
        .unwrap()
}

#[test]
fn go_host_from_checkout_finds_and_replays_the_skip() {
    let temp = tempfile::tempdir().unwrap();
    let dest = temp.path().join("go-counter");
    let cwd = repo_root().join("crates");
    let out = init(&cwd, &dest, &["--kind", "host", "--json"]);
    let doc = json(&out, 0);
    assert_eq!(doc["kind"], "host");
    assert_eq!(doc["language"], "go");
    let binary = format!("counter{}", std::env::consts::EXE_SUFFIX);
    let host = format!("./{binary}");
    let next = doc["nextCommand"].as_str().unwrap();
    let command = format!("go build -o {binary} . && tear test --host {host} --fixed");
    assert!(next.ends_with(&command), "{next}");
    assert!(!next.contains("go get"), "{next}");
    let readme = fs::read_to_string(dest.join("README.md")).unwrap();
    let plant = format!("tear test --host {host} --plant-bug");
    assert!(readme.contains(&plant), "{readme}");
    let build = go(&dest, &["build", "-o", &binary, "."]);
    assert!(build.status.success(), "{}", said(&build));

    let run = |args: &[&str], code| {
        let out = Command::new(tear_bin())
            .current_dir(&dest)
            .args(["--json", "test", "--host", &host])
            .args(args)
            .output()
            .unwrap();
        json(&out, code)
    };
    let failing = run(&["--plant-bug", "--seed", "1", "--runs", "3"], 1);
    let failure = &failing["failure"];
    assert_eq!(failure["origin"]["operator"], "assert:total", "{failing}");
    assert_eq!(failure["steps"].as_array().unwrap().len(), 2, "{failing}");
    let token = failure["replayToken"].as_str().unwrap();
    let replay = run(&["--plant-bug", "--replay", token], 1);
    assert_eq!(replay["reproducedFailure"], true, "{replay}");
    let fixed = run(&["--fixed", "--runs", "3"], 0);
    assert_eq!(fixed["testId"], "counter");
    assert_eq!(fixed["passed"], 3);
}

// The Go PBT binding links the bundled native library on these platforms.
#[cfg(any(
    all(
        target_os = "linux",
        target_env = "gnu",
        any(target_arch = "x86_64", target_arch = "aarch64")
    ),
    all(target_os = "macos", target_arch = "aarch64")
))]
#[test]
fn go_pbt_with_tear_path_checks_the_generated_property() {
    let temp = tempfile::tempdir().unwrap();
    let dest = temp.path().join("9-go-props");
    let root = repo_root();
    let args = ["--kind", "pbt", "--tear-path", root.to_str().unwrap()];
    let out = init(temp.path(), &dest, &args);
    assert!(out.status.success(), "{}", said(&out));
    assert!(said(&out).contains("go test -count=1"));
    assert!(!said(&out).contains("go get"));
    let file = dest.join("reverse_test.go");
    let source = fs::read_to_string(&file).unwrap();
    // Remove one reversal: the generated assertion must find a counterexample.
    fs::write(&file, source.replacen("slices.Reverse(got)", "", 1)).unwrap();
    let failed = go(&dest, &["test", "-count=1"]);
    assert_eq!(failed.status.code(), Some(1), "{}", said(&failed));
    let report = said(&failed);
    assert!(report.contains("PBT_REPLAY=tpbt2_"), "{report}");
    fs::write(file, source).unwrap();
    let fixed = go(&dest, &["test", "-count=1"]);
    assert!(fixed.status.success(), "{}", said(&fixed));
}

#[test]
fn go_scaffolds_outside_checkout_explain_how_to_resolve_dev() {
    let temp = tempfile::tempdir().unwrap();
    for (kind, package) in [("host", "hosts/go"), ("pbt", "pbt/go")] {
        let dest = temp.path().join(kind);
        let out = init(temp.path(), &dest, &["--kind", kind, "--json"]);
        let doc = json(&out, 0);
        let install = format!("go get github.com/nhlmg93/verify/{package}@dev");
        let next = doc["nextCommand"].as_str().unwrap();
        assert!(next.contains(&format!("{install} && ")), "{next}");
        let readme = fs::read_to_string(dest.join("README.md")).unwrap();
        assert!(readme.contains(&install), "{readme}");
        let manifest = fs::read_to_string(dest.join("go.mod")).unwrap();
        assert!(!manifest.contains("require"), "{manifest}");
        assert!(!manifest.contains("replace"), "{manifest}");
    }
    let default = init(temp.path(), &temp.path().join("props"), &[]);
    assert!(default.status.success(), "{}", said(&default));
    assert!(said(&default).contains("go get github.com/nhlmg93/verify/pbt/go@dev"));
}

#[test]
fn go_scaffolds_reject_an_invalid_tear_path_before_writing() {
    let temp = tempfile::tempdir().unwrap();
    for kind in ["host", "pbt"] {
        let dest = temp.path().join(kind);
        let out = init(temp.path(), &dest, &["--kind", kind, "--tear-path", "."]);
        assert_eq!(out.status.code(), Some(3), "{}", said(&out));
        assert!(said(&out).contains("--tear-path"), "{}", said(&out));
        assert!(!dest.exists());
    }
}
