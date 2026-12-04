import type { Collection, CollectionLinkKind, CollectionRole } from "@/api/collections";

export interface LinkCaller {
  id?: number | string | null;
  role?: string | null;
}

export interface LinkedQuery {
  created_by?: number | null;
}

type PersonalFlag = Pick<Collection, "is_personal">;

/**
 * Owner authority over a saved query: its creator or a global admin. Only
 * they create or convert a managed link. The server enforces the
 * same rule; this only decides what the UI offers.
 */
export function canManageLink(query: LinkedQuery, user: LinkCaller | null | undefined): boolean {
  if (!user) return false;
  if (user.role === "admin") return true;
  return query.created_by != null && user.id != null && String(query.created_by) === String(user.id);
}

/**
 * Whether the caller may delete a saved query. Deleting removes it from every
 * collection, so it needs the same owner authority as a managed link.
 */
export function canDeleteSavedQuery(query: LinkedQuery, user: LinkCaller | null | undefined): boolean {
  return canManageLink(query, user);
}

/** Whether the add flow shows the "Collection editors can edit" toggle. */
export function showsLinkToggle(collection: PersonalFlag, query: LinkedQuery, user: LinkCaller | null | undefined): boolean {
  return !collection.is_personal && canManageLink(query, user);
}

/**
 * The kind to send when adding query to collection. The toggle only applies
 * where the caller has owner authority in a shared collection; everything
 * else is a pin.
 */
export function linkKindForAdd(
  collection: PersonalFlag,
  query: LinkedQuery,
  user: LinkCaller | null | undefined,
  editorsCanEdit: boolean,
): CollectionLinkKind {
  if (!editorsCanEdit || !showsLinkToggle(collection, query, user)) return "pin";
  return "managed";
}

/** A move keeps the source link's kind. A personal target takes pins only. */
export function linkKindForMove(sourceKind: CollectionLinkKind, target: PersonalFlag): CollectionLinkKind {
  return target.is_personal ? "pin" : sourceKind;
}

/**
 * Whether the caller curates the collection's list: adds queries and removes
 * pins. Owners and editors do; members read and run.
 */
export function curatesCollection(role: CollectionRole | null | undefined): boolean {
  return role === "owner" || role === "editor";
}

/**
 * Whether the caller may remove a link: an owner or editor removes either
 * kind, and the query's creator or a global admin ends a managed link from any
 * role in the collection.
 */
export function canRemoveLink(
  item: { kind: CollectionLinkKind; query: LinkedQuery },
  user: LinkCaller | null | undefined,
  role: CollectionRole | null | undefined,
): boolean {
  if (!role) return false;
  return curatesCollection(role) || (item.kind === "managed" && canManageLink(item.query, user));
}
