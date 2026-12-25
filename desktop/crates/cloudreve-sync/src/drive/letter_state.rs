use serde::Serialize;

/// What the settings show about a drive's letter.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Default)]
#[serde(rename_all = "snake_case")]
pub enum LetterState {
    /// Switched off.
    #[default]
    Off,
    /// The letter shows the sync folder.
    Active,
    /// The wished letter is used by something else.
    Conflict,
}
