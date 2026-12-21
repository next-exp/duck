-- Minimal NEXT100 replay metadata for decoder_go. The writer uses the
-- label prefix to distinguish PMT and SiPM entries in ChannelMapping.
USE NEXT100DB;

CREATE VIEW ChannelPosition AS
SELECT DISTINCT MinRun, MaxRun, SensorID,
       CONCAT(IF(SensorID < 1000, 'PMT', 'SiPM'), SensorID) AS Label
FROM ChannelMapping;

-- Each PMT FEC uses a pair of source IDs with a common electronics base.
CREATE TABLE FecElecIDBase (
    FecID INT PRIMARY KEY,
    BaseElecID INT NOT NULL,
    MinRun INT NOT NULL DEFAULT 0,
    MaxRun INT NOT NULL DEFAULT 1999999
);
INSERT INTO FecElecIDBase (FecID, BaseElecID) VALUES
    (2, 100), (3, 100), (6, 200), (7, 200),
    (10, 300), (11, 300), (14, 400), (15, 400),
    (18, 500), (19, 500), (22, 600), (23, 600),
    (26, 700), (27, 700);
