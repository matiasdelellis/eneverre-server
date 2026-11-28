export const schedulesState = $state({
  open: false,
  list: [],
  editingId: null, // null = list, "" = create, "<id>" = edit
  listStatus: "",
  listKind: "error",
  formStatus: "",
  formKind: "error",
});
