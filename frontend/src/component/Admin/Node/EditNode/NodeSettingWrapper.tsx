import { Box } from "@mui/material";
import * as React from "react";
import { createContext, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { CSSTransition, SwitchTransition } from "react-transition-group";
import { getNode, updateNode } from "../../../../api/api.ts";
import { Node } from "../../../../api/dashboard.ts";
import { useAppDispatch } from "../../../../redux/hooks.ts";
import FacebookCircularProgress from "../../../Common/CircularProgress.tsx";
import Nothing from "../../../Common/Nothing.tsx";
import { SavingFloat } from "../../Settings/SettingWrapper.tsx";

export interface NodeSettingWrapperProps {
  children: React.ReactNode;
}

export interface NodeSettingContextProps {
  values: Node;
  setNode: (f: (p: Node) => Node) => void;
  formRef?: React.RefObject<HTMLFormElement>;
}

const defaultNode: Node = {
  id: 0,
  capabilities: "",
  settings: {},
};

export const NodeSettingContext = createContext<NodeSettingContextProps>({
  values: { ...defaultNode },
  setNode: () => {},
});

const NodeSettingWrapper = ({ children }: NodeSettingWrapperProps) => {
  const dispatch = useAppDispatch();
  const { t } = useTranslation("dashboard");
  const [values, setValues] = useState<Node>({
    ...defaultNode,
  });
  const [modifiedValues, setModifiedValues] = useState<Node>({
    ...defaultNode,
  });
  const [loading, setLoading] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const formRef = useRef<HTMLFormElement>(null);

  const showSaveButton = useMemo(() => {
    return JSON.stringify(modifiedValues) !== JSON.stringify(values);
  }, [modifiedValues, values]);

  useEffect(() => {
    setLoading(true);
    dispatch(getNode())
      .then((res) => {
        setValues(res);
        setModifiedValues(res);
      })
      .finally(() => {
        setLoading(false);
      });
  }, []);

  const revert = () => {
    setModifiedValues(values);
  };

  const submit = () => {
    if (formRef.current) {
      if (!formRef.current.checkValidity()) {
        formRef.current.reportValidity();
        return;
      }
    }

    setSubmitting(true);
    dispatch(
      updateNode({
        node: { ...modifiedValues },
      }),
    )
      .then((res) => {
        setValues(res);
        setModifiedValues(res);
      })
      .finally(() => {
        setSubmitting(false);
      });
  };

  return (
    <NodeSettingContext.Provider
      value={{
        values: modifiedValues,
        setNode: setModifiedValues,
        formRef,
      }}
    >
      <SwitchTransition>
        <CSSTransition
          addEndListener={(node, done) => node.addEventListener("transitionend", done, false)}
          classNames="fade"
          key={`${loading}`}
        >
          <Box sx={{ mt: 3 }}>
            {loading && (
              <Box
                sx={{
                  pt: 20,
                  height: "100%",
                  display: "flex",
                  justifyContent: "center",
                  alignItems: "center",
                }}
              >
                <FacebookCircularProgress />
              </Box>
            )}
            {/* Without the stored settings there is nothing to edit: saving would replace them by empty ones. */}
            {!loading && !values.id && <Nothing primary={t("application:download.failedToLoad")} />}
            {!loading && !!values.id && (
              <Box>
                {children}
                <SavingFloat in={showSaveButton} submitting={submitting} revert={revert} submit={submit} />
              </Box>
            )}
          </Box>
        </CSSTransition>
      </SwitchTransition>
    </NodeSettingContext.Provider>
  );
};

export default NodeSettingWrapper;
