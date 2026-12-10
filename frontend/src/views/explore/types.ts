import type { CollectionLinkKind } from "@/api/collections";

// Query save form data
export interface SaveQueryFormData {
  name: string;
  description: string;
  source_id: number;
  created_from_team_id?: number | null;
  query_language: 'logchefql' | 'clickhouse-sql' | 'logsql' | 'logql';
  editor_mode: 'builder' | 'native';
  query_content: string;
  // Optional collection to pin the query to on save (new queries only).
  collection_id?: number | null;
  // The link kind for that collection. Omitted or null means a pin.
  collection_kind?: CollectionLinkKind | null;
}
