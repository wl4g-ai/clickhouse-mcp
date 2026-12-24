CREATE DATABASE growth;

CREATE TABLE growth.customer_growth
(
    region String,
    new_customers UInt32 CODEC(ZSTD(1))
)
ENGINE = MergeTree
ORDER BY region;

INSERT INTO growth.customer_growth VALUES ('east', 12), ('west', 8), ('east', 5);
