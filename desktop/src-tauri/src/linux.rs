//! Fylvo: what the app does on a Linux desktop that Windows does through its package (MSIX):
//! starting with the session and the "Open online" entry in the file managers.
//!
//! Both are files in the user's home folder that point at the program. An AppImage moves with
//! every update, so they are written again at every start with the path of the running program.

use std::path::{Path, PathBuf};

/// The command line options the file manager entries pass with the selected path.
pub const VIEW_ONLINE_ARG: &str = "--view-online";
pub const COPY_SHARE_LINK_ARG: &str = "--copy-share-link";
/// Fylvo: keep a folder of a virtual drive on this computer / free its space again.
pub const PIN_ARG: &str = "--pin";
pub const UNPIN_ARG: &str = "--unpin";

/// One file manager entry: its label and the option it passes.
pub struct Entry {
    pub label: String,
    pub arg: &'static str,
}

/// Set by a package whose program path changes with every update (Nix): the command to start
/// the app by (`fylvo-desktop`); the package's own desktop file handles `fylvo://` links.
pub const LAUNCHER_ENV: &str = "FYLVO_LAUNCHER";

/// The program to start: the one the package names, the AppImage file itself when running from
/// one (the path inside the mounted image changes at every start), else the installed binary.
pub fn launcher() -> PathBuf {
    std::env::var_os(LAUNCHER_ENV)
        .or_else(|| std::env::var_os("APPIMAGE"))
        .map(PathBuf::from)
        .or_else(|| std::env::current_exe().ok())
        .unwrap_or_else(|| PathBuf::from("fylvo-desktop"))
}

/// An AppImage brings its own GLib and xkbcommon, built on Ubuntu. Where `/usr/share` is missing
/// (NixOS) xkbcommon finds no keyboard data there and GTK crashes at the start, and the GIO
/// modules the system names are built for its own, newer GLib. Called first, before any thread.
pub fn prepare_appimage_environment() {
    // Also when started from the unpacked image; not with an APPDIR inherited from another one.
    let Some(app_dir) = std::env::var_os("APPDIR").map(PathBuf::from).filter(|dir| {
        dir.is_absolute() && std::env::current_exe().is_ok_and(|exe| exe.starts_with(dir))
    }) else {
        return;
    };
    // The AppImage loads its own GIO modules (GIO_MODULE_DIR of its start script).
    std::env::remove_var("GIO_EXTRA_MODULES");
    let xkb = app_dir.join("usr/share/X11/xkb");
    // A path left from the image before an update is gone.
    let has_xkb = std::env::var_os("XKB_CONFIG_ROOT").is_some_and(|root| Path::new(&root).is_dir());
    if !has_xkb && !Path::new("/usr/share/X11/xkb").exists() && xkb.is_dir() {
        std::env::set_var("XKB_CONFIG_ROOT", xkb);
    }
}

/// The desktop file of the Nix package (that of the deb bundle), which handles `fylvo://` links.
const PACKAGE_DESKTOP_FILE: &str = "Fylvo Desktop.desktop";
const LINK_MIME_TYPE: &str = "x-scheme-handler/fylvo";

/// The browser hands the sign-in back with a `fylvo://` link to the default handler. One left by
/// a removed install (a deleted AppImage, an older package) opens nothing; then the package's
/// own desktop file becomes the default again. For the package; the AppImage registers itself.
pub fn repair_link_handler() {
    let current = link_handler();
    let dirs = application_dirs();
    if desktop_file_works(&current, &dirs) || !desktop_file_works(PACKAGE_DESKTOP_FILE, &dirs) {
        return;
    }
    tracing::info!(target: "main", old = %current, "Setting the handler of fylvo:// links again");
    let _ = std::process::Command::new("xdg-mime")
        .args(["default", PACKAGE_DESKTOP_FILE, LINK_MIME_TYPE])
        .status();
    // A mimeapps.list managed by Home Manager cannot be written.
    if link_handler() != PACKAGE_DESKTOP_FILE {
        tracing::warn!(target: "main", "Failed to set the handler of fylvo:// links");
    }
}

fn link_handler() -> String {
    std::process::Command::new("xdg-mime")
        .args(["query", "default", LINK_MIME_TYPE])
        .output()
        .map(|out| String::from_utf8_lossy(&out.stdout).trim().to_string())
        .unwrap_or_default()
}

/// The folders desktop files are installed in, the user's first.
fn application_dirs() -> Vec<PathBuf> {
    let data_home = std::env::var_os("XDG_DATA_HOME")
        .map(PathBuf::from)
        .or_else(|| Some(home()?.join(".local/share")));
    let data_dirs = std::env::var("XDG_DATA_DIRS").unwrap_or_else(|_| "/usr/local/share:/usr/share".into());
    data_home
        .into_iter()
        .chain(data_dirs.split(':').filter(|dir| !dir.is_empty()).map(PathBuf::from))
        .map(|dir| dir.join("applications"))
        .collect()
}

/// Whether the desktop file `name` is in one of `dirs` and the program it starts is there.
fn desktop_file_works(name: &str, dirs: &[PathBuf]) -> bool {
    if name.is_empty() || name.contains('/') {
        return false;
    }
    let text = dirs.iter().find_map(|dir| std::fs::read_to_string(dir.join(name)).ok());
    let Some(exec) = text.as_deref().and_then(|text| text.lines().find_map(|line| {
        let (key, value) = line.split_once('=')?;
        (key.trim() == "Exec").then(|| value.trim())
    })) else {
        return false;
    };
    let program = match exec.strip_prefix('"') {
        Some(quoted) => quoted.split('"').next().unwrap_or_default(),
        None => exec.split_whitespace().next().unwrap_or_default(),
    };
    program_exists(program)
}

fn program_exists(program: &str) -> bool {
    use std::os::unix::fs::PermissionsExt;
    let runnable = |path: &Path| path.metadata().is_ok_and(|m| m.is_file() && m.permissions().mode() & 0o111 != 0);
    if program.contains('/') {
        return runnable(Path::new(program));
    }
    !program.is_empty()
        && std::env::var_os("PATH").is_some_and(|path| std::env::split_paths(&path).any(|dir| runnable(&dir.join(program))))
}

fn home() -> Option<PathBuf> {
    std::env::var_os("HOME").map(PathBuf::from)
}

/// A path for an `Exec=` line of a `.desktop` file, as the Desktop Entry spec asks: quoted, with
/// `"`, `` ` ``, `$` and `\` escaped inside the quotes, `%` doubled (else a field code), then the
/// backslashes escaped once more for the string value. `None` for a path with a line break or
/// another control character, which no desktop file line can hold.
fn exec_quoted(path: &Path) -> Option<String> {
    let text = path.to_string_lossy();
    if text.chars().any(|c| c.is_control()) {
        return None;
    }
    let mut quoted = String::from("\"");
    for c in text.chars() {
        match c {
            '"' | '`' | '$' | '\\' => {
                quoted.push('\\');
                quoted.push(c);
            }
            '%' => quoted.push_str("%%"),
            _ => quoted.push(c),
        }
    }
    quoted.push('"');
    Some(quoted.replace('\\', "\\\\"))
}

/// A path for a POSIX shell script (single quotes).
fn shell_quoted(path: &Path) -> String {
    format!("'{}'", path.to_string_lossy().replace('\'', "'\\''"))
}

fn autostart_file() -> Option<PathBuf> {
    Some(home()?.join(".config/autostart/fylvo-desktop.desktop"))
}

fn autostart_entry(program: &Path) -> Option<String> {
    Some(format!(
        "[Desktop Entry]\nType=Application\nName=Fylvo Desktop\nExec={}\nIcon=fylvo-desktop\nTerminal=false\nX-GNOME-Autostart-enabled=true\n",
        exec_quoted(program)?
    ))
}

/// Whether the app starts with the session.
pub fn autostart_enabled() -> bool {
    autostart_file().is_some_and(|file| file.exists())
}

pub fn enable_autostart_default() -> std::io::Result<()> {
    let file = autostart_file().ok_or_else(|| std::io::Error::other("no home folder"))?;
    if !file.with_extension("disabled").exists() && !file.exists() {
        set_autostart(true)?;
    }
    Ok(())
}

/// Switch starting with the session on or off.
pub fn set_autostart(enabled: bool) -> std::io::Result<()> {
    let file = autostart_file()
        .ok_or_else(|| std::io::Error::other("no home folder"))?;
    let disabled = file.with_extension("disabled");
    if enabled {
        let entry = autostart_entry(&launcher())
            .ok_or_else(|| std::io::Error::other("the program path cannot be written to a desktop file"))?;
        write_file(&file, &entry, false)?;
        match std::fs::remove_file(disabled) {
            Err(e) if e.kind() != std::io::ErrorKind::NotFound => Err(e),
            _ => Ok(()),
        }
    } else {
        write_file(&disabled, "disabled\n", false)?;
        match std::fs::remove_file(&file) {
            Err(e) if e.kind() != std::io::ErrorKind::NotFound => Err(e),
            _ => Ok(()),
        }
    }
}

fn write_file(path: &Path, content: &str, executable: bool) -> std::io::Result<()> {
    use std::os::unix::fs::PermissionsExt;
    if let Some(parent) = path.parent() {
        std::fs::create_dir_all(parent)?;
    }
    if std::fs::read_to_string(path).is_ok_and(|old| old == content) {
        return Ok(());
    }
    std::fs::write(path, content)?;
    let mode = if executable { 0o755 } else { 0o644 };
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(mode))
}

/// GNOME Files (Nautilus) runs scripts from this folder for the selected files.
fn nautilus_script(program: &Path, arg: &str) -> String {
    format!(
        "#!/bin/sh\n# Fylvo Desktop: pass the selected files to the app ({arg}).\nprintf '%s' \"$NAUTILUS_SCRIPT_SELECTED_FILE_PATHS\" | while IFS= read -r path || [ -n \"$path\" ]; do\n  [ -n \"$path\" ] && {} {} \"$path\"\ndone\n",
        shell_quoted(program),
        arg
    )
}

/// Dolphin (KDE) reads service menus from this folder.
fn dolphin_menu(program: &Path, entries: &[Entry]) -> Option<String> {
    let program = exec_quoted(program)?;
    let id = |arg: &str| format!("fylvo{}", arg.trim_start_matches('-').replace('-', ""));
    let ids: Vec<String> = entries.iter().map(|e| id(e.arg)).collect();
    let mut menu = format!(
        "[Desktop Entry]\nType=Service\nMimeType=all/all;inode/directory;\nActions={};\nX-KDE-Priority=TopLevel\n",
        ids.join(";")
    );
    for entry in entries {
        let label = entry.label.replace(['\n', '\r'], " ");
        menu.push_str(&format!(
            "\n[Desktop Action {}]\nName={label}\nIcon=fylvo-desktop\nExec={program} {} %f\n",
            id(entry.arg),
            entry.arg
        ));
    }
    Some(menu)
}

/// Write the file manager entries and refresh the autostart entry, with the path of the
/// running program. Failures are logged; the app works without them.
pub fn install_desktop_integration(entries: &[Entry]) {
    let Some(home) = home() else {
        return;
    };
    let program = launcher();
    let Some(dolphin) = dolphin_menu(&program, entries) else {
        tracing::warn!(target: "main", path = %program.display(), "Program path with a line break, no file manager entries");
        return;
    };
    let scripts = home.join(".local/share/nautilus/scripts");
    let labels: Vec<String> = entries.iter().map(|e| e.label.replace('/', "-")).collect();
    let mut files: Vec<(PathBuf, String, bool)> = entries
        .iter()
        .zip(&labels)
        .map(|(e, label)| (scripts.join(label), nautilus_script(&program, e.arg), true))
        .collect();
    files.push((home.join(".local/share/kio/servicemenus/fylvo-desktop.desktop"), dolphin, true));
    for (path, content, executable) in files {
        if let Err(e) = write_file(&path, &content, executable) {
            tracing::warn!(target: "main", path = %path.display(), error = %e, "Failed to install file manager entry");
        }
    }
    // Labels of an older language stay behind otherwise.
    remove_old_nautilus_scripts(&scripts, &labels);
    if autostart_enabled() {
        if let Err(e) = set_autostart(true) {
            tracing::warn!(target: "main", error = %e, "Failed to refresh the autostart entry");
        }
    }
}

fn remove_old_nautilus_scripts(folder: &Path, labels: &[String]) {
    let Ok(entries) = std::fs::read_dir(folder) else {
        return;
    };
    for entry in entries.flatten() {
        let ours = std::fs::read_to_string(entry.path())
            .is_ok_and(|text| text.starts_with("#!/bin/sh\n# Fylvo Desktop:"));
        let name = entry.file_name().to_string_lossy().to_string();
        if ours && !labels.contains(&name) {
            let _ = std::fs::remove_file(entry.path());
        }
    }
}

/// A file manager command in a command line: the option and the path after it.
pub fn file_command(argv: &[String]) -> Option<(&'static str, PathBuf)> {
    [VIEW_ONLINE_ARG, COPY_SHARE_LINK_ARG, PIN_ARG, UNPIN_ARG].into_iter().find_map(|option| {
        let at = argv.iter().position(|arg| arg == option)?;
        argv.get(at + 1).map(|path| (option, PathBuf::from(path)))
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_handler_whose_program_is_gone_does_not_work() {
        let dir = tempfile::tempdir().unwrap();
        let apps = dir.path().join("applications");
        let program = dir.path().join("my app");
        let entry = |exec: &str| format!("[Desktop Entry]\nType=Application\nExec={exec} %u\n");
        let not_runnable = dir.path().join("not runnable");
        write_file(&not_runnable, "", false).unwrap();
        write_file(&apps.join("not-runnable.desktop"), &entry(&exec_quoted(&not_runnable).unwrap()), false).unwrap();
        std::fs::copy("/bin/sh", &program).unwrap();
        write_file(&apps.join("good.desktop"), &entry(&exec_quoted(&program).unwrap()), false).unwrap();
        write_file(&apps.join("by-name.desktop"), "[Desktop Entry]\nExec = sh %u\n", false).unwrap();
        write_file(&apps.join("gone.desktop"), &entry("\"/nowhere/Fylvo.AppImage\""), false).unwrap();
        let dirs = [dir.path().join("elsewhere"), apps];
        assert!(desktop_file_works("good.desktop", &dirs));
        assert!(desktop_file_works("by-name.desktop", &dirs));
        assert!(!desktop_file_works("gone.desktop", &dirs));
        assert!(!desktop_file_works("not-runnable.desktop", &dirs));
        assert!(!desktop_file_works("missing.desktop", &dirs));
        assert!(!desktop_file_works("", &dirs));
    }

    #[test]
    fn paths_are_quoted_for_desktop_files_and_shell() {
        let odd = Path::new("/home/a b/it's \"$x\".AppImage");
        // Inside the quotes `\"` and `\$`, then every backslash doubled for the string value.
        assert_eq!(exec_quoted(odd).unwrap(), "\"/home/a b/it's \\\\\"\\\\$x\\\\\".AppImage\"");
        assert_eq!(shell_quoted(odd), "'/home/a b/it'\\''s \"$x\".AppImage'");
        assert_eq!(exec_quoted(Path::new("/a/100%.AppImage")).unwrap(), "\"/a/100%%.AppImage\"");
        assert_eq!(exec_quoted(Path::new("/a/b\nExec=evil")), None);
    }

    #[test]
    fn the_nautilus_script_passes_every_selected_path() {
        let dir = tempfile::tempdir().unwrap();
        let log = dir.path().join("log");
        let fake = dir.path().join("fake program");
        write_file(
            &fake,
            &format!("#!/bin/sh\necho \"$1|$2\" >> {}\n", shell_quoted(&log)),
            true,
        )
        .unwrap();
        let script = dir.path().join("script");
        write_file(&script, &nautilus_script(&fake, VIEW_ONLINE_ARG), true).unwrap();
        let status = std::process::Command::new(&script)
            .env("NAUTILUS_SCRIPT_SELECTED_FILE_PATHS", "/a/one.txt\n/a/two words.txt")
            .status()
            .unwrap();
        assert!(status.success());
        assert_eq!(
            std::fs::read_to_string(&log).unwrap(),
            "--view-online|/a/one.txt\n--view-online|/a/two words.txt\n"
        );
    }
}
