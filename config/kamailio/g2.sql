-- Copyright The DRA VoIP Authors.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--     http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software
-- distributed under the License is distributed on an "AS IS" BASIS,
-- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
-- See the License for the specific language governing permissions and
-- limitations under the License.

-- Applied after Kamailio's dialog-create.sql. A dialog row INSERT that
-- timed out still runs, and the dialog module sends it again: each one
-- replaces the older row, so a dialog has one row.
DROP INDEX dialog_hash_idx;
CREATE UNIQUE INDEX dialog_hash_idx ON dialog (hash_entry, hash_id);

CREATE FUNCTION dialog_replace() RETURNS trigger AS $$
BEGIN
	DELETE FROM dialog WHERE hash_entry = NEW.hash_entry AND hash_id = NEW.hash_id;
	RETURN NEW;
END
$$ LANGUAGE plpgsql;

CREATE TRIGGER dialog_replace BEFORE INSERT ON dialog
	FOR EACH ROW EXECUTE FUNCTION dialog_replace();
