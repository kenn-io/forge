ALTER TABLE forge_projects ADD COLUMN default_branch_explicit INTEGER NOT NULL DEFAULT 0;

UPDATE forge_projects
SET default_branch_explicit = 1
WHERE TRIM(COALESCE(default_branch, '')) != '';
