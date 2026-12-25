// The shared pieces of a list view, so every list behaves the same:
// PageHeader for the title; SearchInput and SortHeader with the
// useTableSearchSort composable (sort named items A to Z first, and pass a
// persistKey); RowActionsMenu for Duplicate and Delete, with a primary action
// such as Edit kept inline as a ghost icon button; components/ui/ConfirmDialog
// for every destructive action; EmptyState and LoadingState for the empty,
// no-match and loading states; ListPager with pageRows for a list that can
// grow long. A duplicate is named with common.copyName.
// src/__tests__/listViewGuard.test.ts holds the parts a test can check.
export { default as PageHeader } from "./PageHeader.vue";
export { default as PageSection } from "./PageSection.vue";
export { default as EmptyState } from "./EmptyState.vue";
export { default as LoadingState } from "./LoadingState.vue";
export { default as SortHeader } from "./SortHeader.vue";
export { default as ListPager } from "./ListPager.vue";
export { default as SearchInput } from "./SearchInput.vue";
export { default as RowActionsMenu } from "./RowActionsMenu.vue";
