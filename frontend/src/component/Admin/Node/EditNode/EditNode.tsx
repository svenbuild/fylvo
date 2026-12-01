import { Container } from "@mui/material";
import { useTranslation } from "react-i18next";
import AdminPage from "../../Common/AdminPage.tsx";
import PageHeader from "../../../Pages/PageHeader";
import CapabilitiesSection from "./CapabilitiesSection";
import NodeForm from "./NodeForm";
import NodeSettingWrapper from "./NodeSettingWrapper";

// Fylvo: the downloader of this server and what tasks may do on it.
const EditNode = () => {
  const { t } = useTranslation();

  return (
    <AdminPage>
      <Container maxWidth="xl">
        <PageHeader title={t("navbar.remoteDownload")} />
        <NodeSettingWrapper>
          <NodeForm>
            <CapabilitiesSection />
          </NodeForm>
        </NodeSettingWrapper>
      </Container>
    </AdminPage>
  );
};

export default EditNode;
