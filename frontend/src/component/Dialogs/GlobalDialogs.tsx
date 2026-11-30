import { useAppSelector } from "../../redux/hooks.ts";
import PinToSidebar from "../FileManager/Dialogs/PinToSidebar.tsx";
import ShortcutsDialog from "../FileManager/Dialogs/ShortcutsDialog.tsx";
import Confirmation from "./Confirmation.tsx";
import SelectOption from "./SelectOption.tsx";

const GlobalDialogs = () => {
  const selectOptionOpen = useAppSelector((state) => state.globalState.selectOptionDialogOpen);
  return (
    <>
      <Confirmation />
      <PinToSidebar />
      <ShortcutsDialog />
      {selectOptionOpen != undefined && <SelectOption />}
    </>
  );
};

export default GlobalDialogs;
