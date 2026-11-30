-- Roll the code back before this: a release that reads the table would lose the rows it holds.
DROP TABLE IF EXISTS migration_history_records;
