//! Fylvo: the client a manual mount uses, with the id its server events are sent to (see `e2e.rs`).

use super::*;

/// A client as the app has it: with the id the server knows its event subscription by.
pub(super) async fn client(server: &Server) -> Arc<Client> {
    let mut config = ClientConfig::new(server.url.clone()).with_client_id(uuid::Uuid::new_v4().to_string());
    config.hide_own_uploads = true;
    let client = Client::new(config);
    client.set_tokens(server.access_token.clone(), server.refresh_token.clone()).await;
    Arc::new(client)
}
