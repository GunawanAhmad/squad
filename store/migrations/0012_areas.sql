-- The daily assistant's grouping is an "area": "project" now means the office
-- project only. The data stays, under the new name.
ALTER TABLE projects RENAME TO areas;
ALTER INDEX projects_name RENAME TO areas_name;
ALTER TABLE tasks RENAME COLUMN project_id TO area_id;
ALTER TABLE activities RENAME COLUMN project_id TO area_id;
