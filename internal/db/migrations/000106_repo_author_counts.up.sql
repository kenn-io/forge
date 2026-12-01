CREATE TABLE forge_repo_author_counts (
    repo_id INTEGER NOT NULL REFERENCES forge_repos(id) ON DELETE CASCADE,
    author TEXT NOT NULL,
    item_count INTEGER NOT NULL,
    PRIMARY KEY (repo_id, author)
) WITHOUT ROWID;

INSERT INTO forge_repo_author_counts (repo_id, author, item_count)
SELECT repo_id, author, SUM(n) FROM (
    SELECT repo_id, author, COUNT(*) AS n FROM forge_merge_requests WHERE author <> '' GROUP BY repo_id, author
    UNION ALL
    SELECT repo_id, author, COUNT(*) FROM forge_issues WHERE author <> '' GROUP BY repo_id, author
) GROUP BY repo_id, author;

CREATE TRIGGER forge_merge_requests_author_counts_insert AFTER INSERT ON forge_merge_requests
WHEN NEW.author <> ''
BEGIN
    INSERT INTO forge_repo_author_counts (repo_id, author, item_count) VALUES (NEW.repo_id, NEW.author, 1)
    ON CONFLICT (repo_id, author) DO UPDATE SET item_count = item_count + 1;
END;

CREATE TRIGGER forge_merge_requests_author_counts_delete AFTER DELETE ON forge_merge_requests
WHEN OLD.author <> ''
BEGIN
    UPDATE forge_repo_author_counts SET item_count = item_count - 1 WHERE repo_id = OLD.repo_id AND author = OLD.author;
    DELETE FROM forge_repo_author_counts WHERE repo_id = OLD.repo_id AND author = OLD.author AND item_count = 0;
END;

CREATE TRIGGER forge_merge_requests_author_counts_update AFTER UPDATE OF repo_id, author ON forge_merge_requests
WHEN OLD.repo_id IS NOT NEW.repo_id OR OLD.author IS NOT NEW.author
BEGIN
    UPDATE forge_repo_author_counts SET item_count = item_count - 1 WHERE repo_id = OLD.repo_id AND author = OLD.author AND OLD.author <> '';
    DELETE FROM forge_repo_author_counts WHERE repo_id = OLD.repo_id AND author = OLD.author AND item_count = 0;
    INSERT INTO forge_repo_author_counts (repo_id, author, item_count)
    SELECT NEW.repo_id, NEW.author, 1 WHERE NEW.author <> ''
    ON CONFLICT (repo_id, author) DO UPDATE SET item_count = item_count + 1;
END;

CREATE TRIGGER forge_issues_author_counts_insert AFTER INSERT ON forge_issues
WHEN NEW.author <> ''
BEGIN
    INSERT INTO forge_repo_author_counts (repo_id, author, item_count) VALUES (NEW.repo_id, NEW.author, 1)
    ON CONFLICT (repo_id, author) DO UPDATE SET item_count = item_count + 1;
END;

CREATE TRIGGER forge_issues_author_counts_delete AFTER DELETE ON forge_issues
WHEN OLD.author <> ''
BEGIN
    UPDATE forge_repo_author_counts SET item_count = item_count - 1 WHERE repo_id = OLD.repo_id AND author = OLD.author;
    DELETE FROM forge_repo_author_counts WHERE repo_id = OLD.repo_id AND author = OLD.author AND item_count = 0;
END;

CREATE TRIGGER forge_issues_author_counts_update AFTER UPDATE OF repo_id, author ON forge_issues
WHEN OLD.repo_id IS NOT NEW.repo_id OR OLD.author IS NOT NEW.author
BEGIN
    UPDATE forge_repo_author_counts SET item_count = item_count - 1 WHERE repo_id = OLD.repo_id AND author = OLD.author AND OLD.author <> '';
    DELETE FROM forge_repo_author_counts WHERE repo_id = OLD.repo_id AND author = OLD.author AND item_count = 0;
    INSERT INTO forge_repo_author_counts (repo_id, author, item_count)
    SELECT NEW.repo_id, NEW.author, 1 WHERE NEW.author <> ''
    ON CONFLICT (repo_id, author) DO UPDATE SET item_count = item_count + 1;
END;
