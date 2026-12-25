use win32_notif::{
    NotifError, NotificationBuilder, ToastsNotifier,
    notification::visual::{Image, Placement, Text, text::HintStyle},
};

use crate::config::ConfigManager;

const APP_NAME: &str = "Fylvo.Sync";

/// Fylvo: a notification that cannot be shown is logged. It must not stop its caller, often a
/// sync pass.
fn or_log(shown: Result<(), NotifError>) {
    if let Err(e) = shown {
        tracing::warn!(target: "toast", error = ?e, "Failed to show a notification");
    }
}

pub fn send_general_text_toast(title: &str, message: &str) {
    or_log((|| {
        let notifier = ToastsNotifier::new(APP_NAME)?;

        let notif = NotificationBuilder::new()
            .visual(
                Text::create(1, title)
                    .with_align_center(true)
                    .with_wrap(true)
                    .with_style(HintStyle::Title),
            )
            .visual(
                Text::create(2, message)
                    .with_align_center(true)
                    .with_wrap(true)
                    .with_style(HintStyle::Body),
            )
            .build(0, &notifier, "01", "readme")?;

        notif.show()
    })());
}

/// Send a toast notification with a warning icon.
pub fn send_warning_toast(title: &str, message: &str) {
    or_log((|| {
        let notifier = ToastsNotifier::new(APP_NAME)?;

        let notif = NotificationBuilder::new()
            .visual(
                Text::create(1, title)
                    .with_align_center(true)
                    .with_wrap(true)
                    .with_style(HintStyle::Title),
            )
            .visual(
                Text::create(2, message)
                    .with_align_center(true)
                    .with_wrap(true)
                    .with_style(HintStyle::Body),
            )
            .visual(
                Image::create(3, "ms-appx:///Images/warning.svg")
                    .with_placement(Placement::AppLogoOverride)
            )
            .build(0, &notifier, "01", "warning")?;

        notif.show()
    })());
}

/// Fylvo: a mass deletion is held. Always shown (safety), a click opens the settings where
/// the user confirms or cancels it.
pub fn send_mass_deletion_toast(drive_id: &str, side: crate::drive::guard::DeletionSide, count: i64) {
    use crate::drive::guard::DeletionSide;
    let (title, message) = match side {
        DeletionSide::Server => (
            t!("massDeleteServerTitle"),
            t!("massDeleteServerMessage", "count" => count),
        ),
        DeletionSide::Local => (
            t!("massDeleteLocalTitle"),
            t!("massDeleteLocalMessage", "count" => count),
        ),
    };
    // Runs inside a sync pass: a failing toast must not stop it.
    let Ok(notifier) = ToastsNotifier::new(APP_NAME) else {
        tracing::warn!(target: "toast", "Failed to create notifier for mass deletion toast");
        return;
    };
    let notif = NotificationBuilder::new()
        .visual(
            Text::create(1, &title)
                .with_align_center(true)
                .with_wrap(true)
                .with_style(HintStyle::Title),
        )
        .visual(
            Text::create(2, &message)
                .with_align_center(true)
                .with_wrap(true)
                .with_style(HintStyle::Body),
        )
        .visual(
            Image::create(3, "ms-appx:///Images/warning.svg")
                .with_placement(Placement::AppLogoOverride)
        )
        .with_launch("action=settings")
        .build(0, &notifier, &format!("mass_delete_{}", drive_id), "mass_delete");
    match notif {
        Ok(notif) => {
            if let Err(e) = notif.show() {
                tracing::warn!(target: "toast", error = ?e, "Failed to show mass deletion toast");
            }
        }
        Err(e) => tracing::warn!(target: "toast", error = ?e, "Failed to build mass deletion toast"),
    }
}

/// Send a toast notification for token expiry.
/// Uses drive_id as the tag to prevent duplicate notifications for the same drive.
/// Respects the notify_credential_expired config setting.
pub fn send_token_expiry_toast(drive_id: &str, title: &str, message: &str) {
    // Check if credential expired notifications are enabled
    if let Some(config) = ConfigManager::try_get() {
        if !config.notify_credential_expired() {
            tracing::debug!(target: "toast", "Token expiry notification suppressed by config");
            return;
        }
    }

    or_log((|| {
        let notifier = ToastsNotifier::new(APP_NAME)?;

        let notif = NotificationBuilder::new()
            .visual(
                Text::create(1, title)
                    .with_align_center(true)
                    .with_wrap(true)
                    .with_style(HintStyle::Title),
            )
            .visual(
                Text::create(2, message)
                    .with_align_center(true)
                    .with_wrap(true)
                    .with_style(HintStyle::Body),
            )
            .visual(
                Image::create(3, "ms-appx:///Images/warning.svg")
                    .with_placement(Placement::AppLogoOverride)
            )
            .with_launch("action=settings")
            .build(0, &notifier, &format!("token_expiry_{}", drive_id), "token_expiry")?;

        notif.show()
    })());
}

/// Send a toast notification for a file conflict. Respects the notify_file_conflict config setting.
pub fn send_conflict_toast(title: &str, message: &str) {
    if let Some(config) = ConfigManager::try_get() {
        if !config.notify_file_conflict() {
            tracing::debug!(target: "toast", "Conflict notification suppressed by config");
            return;
        }
    }
    send_general_text_toast(title, message);
}
